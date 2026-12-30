package behaviour

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/modulestf/facts/internal/facts"
)

// Reasons a plan that shows an argument or a block does not cover the change
// to it. The trigger keeps L4, as with reasonBlock; covered refuses it.
const (
	reasonNotShown = "the changed part is not a constant at both revisions, so an example can plan the same while another caller does not"
	reasonBlockArg = "a plan names the block, which does not show that this argument of it had a value"
	// reasonWhole is followed by the part that decides it.
	reasonWhole = "a planned address does not show that every part of an added block is used: "
)

// uncoveredReasons are the reasons no plan covers a trigger.
var uncoveredReasons = []string{reasonBlock, reasonSiblings, reasonNotShown, reasonBlockArg, reasonWhole}

// showsArg returns why a planned value of an argument does not show that its
// change is used, or "". nested is set for an argument inside a block, which the
// plan record does not name: its own block is made, but it may be null, and
// a removed one leaves no name.
func (d *decomposer) showsArg(bx, hx *exprInfo, nested bool, shape argumentShape) string {
	switch {
	case hx == nil && nested:
		return reasonBlockArg
	case hx == nil && !fixed(d.base, bx.expr),
		hx != nil && bx == nil && !fixed(d.head, hx.expr) && !d.keeps(nil, hx),
		hx != nil && bx != nil && !d.used(bx, hx, shape):
		return reasonNotShown
	case hx == nil:
		return ""
	case nested && !neverNull(hx.expr):
		return reasonBlockArg
	}
	return ""
}

// showsBlock is showsArg for every change in a block a plan shows was made
// (planShowsBlock). b is nil for a block the change adds: it is new as a
// whole, so an argument of it that is null there is no change to a caller.
func (d *decomposer) showsBlock(bsrc, hsrc []byte, b, h *hclsyntax.Block, ctx *resourceCtx) string {
	side := func(b *hclsyntax.Body, name string, src []byte) *exprInfo {
		if b == nil || b.Attributes[name] == nil {
			return nil
		}
		return &exprInfo{b.Attributes[name].Expr, src}
	}
	// Only labels and content see the iterator. A changed for_each can
	// change even a byte-identical read, such as var.map[rule.value].
	// An iterator named local or var hides the module binding that fixed
	// and keeps would otherwise consult for a changed expression.
	var iterator string
	var eachChanged bool
	if b != nil && h.Type == "dynamic" {
		bf, hf := forEachOf(b, bsrc), forEachOf(h, hsrc)
		if bf == nil || hf == nil || len(h.Labels) != 1 {
			return reasonNotShown
		}
		eachChanged = bf.key() != hf.key()
		iterator = h.Labels[0]
		if it := h.Body.Attributes["iterator"]; it != nil {
			iterator = hcl.ExprAsKeyword(it.Expr)
		}
	}
	unmade := false
	var walk func(bb, hb *hclsyntax.Body, dynamic bool, path []string) string
	walk = func(bb, hb *hclsyntax.Body, dynamic bool, path []string) string {
		if bb != nil {
			for _, name := range sortedAttrNames(bb) {
				if hb.Attributes[name] == nil {
					return reasonBlockArg
				}
			}
		}
		for _, name := range sortedAttrNames(hb) {
			bx, hx := side(bb, name, bsrc), side(hb, name, hsrc)
			same := bx != nil && bx.key() == hx.key()
			shadows := !same && (iterator == "local" || iterator == "var")
			if (!dynamic || name == "labels") && (eachChanged || shadows) &&
				(readsIterator(bx, iterator) || readsIterator(hx, iterator)) {
				return reasonNotShown
			}
			if same {
				continue
			}
			// No caller of the base has a block that the defaults of added
			// variables make none of, whatever its content reads. The made
			// side of its for_each is then never evaluated for them.
			if unmade && (shown(d.head, hx.expr) || dynamic && name == "for_each" && madeShown(d.head, hx.expr)) {
				continue
			}
			if bb == nil && dynamic && name == "for_each" && !fixed(d.head, hx.expr) {
				return reasonNotShown // a null default is no missing argument here: it fails the plan
			}
			// Terraform consumes the dynamic block's for_each and labels
			// directly. Its content can be converted by the provider schema.
			var shape argumentShape
			switch {
			case dynamic && name == "for_each":
				shape.direct = true
			case dynamic && name == "labels":
				shape.typ = cty.List(cty.String)
			case !dynamic:
				shape = d.c.argumentShape(ctx, append(path, name))
			}
			if why := d.showsArg(bx, hx, bb != nil && (!dynamic || name != "for_each"), shape); why != "" {
				return why
			}
		}
		if bb != nil && len(bb.Blocks) != len(hb.Blocks) {
			return reasonBlock
		}
		// Static blocks inside dynamic content share the outer trigger.
		// Check each changed group once, before comparing its arguments.
		if bb != nil && len(hb.Blocks) > 1 {
			bg, hg := groups(bb), groups(hb)
			for k, group := range hg {
				if len(group) > 1 && d.c.mayMerge(ctx, append(path, k), bg, hg) {
					if _, _, same := firstDiff(bsrc, hsrc, bg[k], group); !same {
						return reasonSiblings
					}
				}
			}
		}
		for i, nb := range hb.Blocks {
			var in *hclsyntax.Body
			if bb != nil {
				if bb.Blocks[i].Type != nb.Type || !slices.Equal(bb.Blocks[i].Labels, nb.Labels) {
					return reasonBlock
				}
				in = bb.Blocks[i].Body
			}
			next := path
			if !dynamic { // content is not a level in the schema
				next = append(path, nb.Type)
			}
			if why := walk(in, nb.Body, false, next); why != "" {
				return why
			}
		}
		return ""
	}
	if b == nil && h.Type == "dynamic" && h.Body.Attributes["for_each"] != nil {
		unmade = d.emptyByDefault(h.Body.Attributes["for_each"].Expr)
	}
	return walk(bodyOf(b), h.Body, h.Type == "dynamic", []string{strings.TrimPrefix(groupKey(h), "dynamic.")})
}

func readsIterator(x *exprInfo, name string) bool {
	return x != nil && slices.ContainsFunc(x.expr.Variables(), func(tr hcl.Traversal) bool {
		return tr.RootName() == name
	})
}

// showsWhole returns why the planned address of a resource, data source or
// module call the change adds does not show that all of it is used, or "": it
// holds a dynamic block, a block that runs at apply, or an argument that can
// hide a part of its value, other than the count or for_each the planned
// instance decides.
func (d *decomposer) showsWhole(h *hclsyntax.Block) string {
	what := ""
	var walk func(b *hclsyntax.Body, top bool)
	walk = func(b *hclsyntax.Body, top bool) {
		for _, name := range sortedAttrNames(b) {
			e := b.Attributes[name].Expr
			if what != "" || top && (name == "count" || name == "for_each") && madeShown(d.head, e) {
				continue
			}
			if !shown(d.head, e) {
				what = "the argument " + shortName(name) + " can hide a part of its value"
			}
		}
		for _, nb := range b.Blocks {
			switch {
			case what != "":
				return
			case top && (nb.Type == "provisioner" || nb.Type == "connection"):
				what = "a " + nb.Type + " block runs at apply"
			case top && nb.Type == "lifecycle" && len(nb.Body.Blocks) > 0:
				// A condition not known at plan is checked at apply.
				what = "lifecycle block " + shortName(nb.Body.Blocks[0].Type) + " can run at apply"
			case nb.Type == "dynamic":
				what = "it holds a dynamic block " + shortName(strings.Join(nb.Labels, "."))
			default:
				walk(nb.Body, false)
			}
		}
	}
	walk(h.Body, true)
	if what == "" {
		return ""
	}
	return reasonWhole + what
}

// shortName is a name for a reason: as written when it is a short
// identifier, else a fixed text, since a label can hold anything.
func shortName(name string) string {
	if len(name) <= 64 && hclsyntax.ValidIdentifier(name) {
		return name
	}
	return "with another name"
}

// madeShown reports a count or for_each that is not on the list of shown and
// that a planned instance shows the whole of all the same: a conditional that
// makes nothing on its other side, with the side that made the instance on the
// list and a condition then known to be true or false whole.
func madeShown(v *view, e hclsyntax.Expression) bool {
	c, ok := unwrap(e).(*hclsyntax.ConditionalExpr)
	if !ok {
		return false
	}
	made := madeSide(c)
	if made == nil || !shown(v, made) {
		return false
	}
	if made == c.FalseResult {
		return shown(v, c.Condition)
	}
	return allTrue(v, c.Condition)
}

// allTrue reports a condition each part of which is known when it is true: a
// chain of && in place or behind a local, of parts on the list of shown.
func allTrue(v *view, e hclsyntax.Expression) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd {
			return allTrue(v, x.LHS) && allTrue(v, x.RHS)
		}
	case *hclsyntax.ScopeTraversalExpr:
		if x.Traversal.RootName() == "local" && len(x.Traversal) == 2 {
			return v.chainLocal(attrName(x.Traversal[1]))
		}
	}
	return shown(v, e)
}

// madeSide is the side of a count or for_each conditional whose other side
// makes nothing, a literal 0 or an empty tuple or object, or nil.
func madeSide(c *hclsyntax.ConditionalExpr) hclsyntax.Expression {
	empty := func(e hclsyntax.Expression) bool {
		switch x := unwrap(e).(type) {
		case *hclsyntax.LiteralValueExpr:
			return x.Val.RawEquals(cty.Zero)
		case *hclsyntax.TupleConsExpr:
			return len(x.Exprs) == 0
		case *hclsyntax.ObjectConsExpr:
			return len(x.Items) == 0
		}
		return false
	}
	switch {
	case empty(c.FalseResult):
		return c.TrueResult
	case empty(c.TrueResult):
		return c.FalseResult
	}
	return nil
}

// used compares individual parts only when conversion keeps them separate.
// Otherwise the entire change must be fixed for callers of the base.
func (d *decomposer) used(b, h *exprInfo, shape argumentShape) bool {
	if fixed(d.base, b.expr) && fixed(d.head, h.expr) || d.keeps(b, h) {
		return true
	}
	bp, okB := parts(b.expr)
	hp, okH := parts(h.expr)
	if !okB || !okH || !sameForm(b.expr, h.expr) {
		return false
	}
	// Indented heredocs can give identical source slices different values
	// when the least-indented line changes elsewhere in the template.
	same := func(x, y hclsyntax.Expression) bool {
		if a, ok := unwrap(x).(*hclsyntax.LiteralValueExpr); ok {
			b, ok := unwrap(y).(*hclsyntax.LiteralValueExpr)
			return ok && a.Val.RawEquals(b.Val)
		}
		return sameForm(x, y) && bytes.Equal(x.Range().SliceBytes(b.src), y.Range().SliceBytes(h.src))
	}
	compare := func(x, y hclsyntax.Expression, ty cty.Type) bool {
		return d.used(&exprInfo{x, b.src}, &exprInfo{y, h.src}, argumentShape{typ: ty})
	}
	ty := shape.typ
	var elem cty.Type
	switch unwrap(b.expr).(type) {
	case *hclsyntax.ObjectConsExpr:
		if !shape.direct && !ty.IsMapType() && !ty.IsObjectType() {
			return false
		}
		bv, hv := byKey(bp), byKey(hp)
		for k, x := range bv {
			y := hv[k]
			if y != nil && same(x, y) {
				continue
			}
			switch {
			case ty.IsObjectType():
				if !ty.HasAttribute(k) {
					return false // conversion discards extra keys
				}
				elem = ty.AttributeType(k)
			case ty.IsMapType():
				elem = ty.ElementType()
			}
			if y == nil && !fixed(d.base, x) || y != nil && !compare(x, y, elem) {
				return false
			}
		}
		for k, y := range hv {
			if bv[k] == nil && (ty.IsObjectType() && !ty.HasAttribute(k) || !fixed(d.head, y)) {
				return false
			}
		}
		return true
	case *hclsyntax.TupleConsExpr:
		// A set can merge an element with a caller's input.
		if ty.IsListType() || ty.IsSetType() && len(bp) == 1 && len(hp) == 1 {
			elem = ty.ElementType()
		} else if !shape.direct {
			return false
		}
	case *hclsyntax.TemplateWrapExpr:
		// A single interpolation returns the wrapped value unchanged.
		return compare(bp[0], hp[0], ty)
	case *hclsyntax.TemplateExpr:
		if !ty.Equals(cty.String) {
			return false
		}
	default:
		return false
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[0], hp[0]) {
		bp, hp = bp[1:], hp[1:]
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[len(bp)-1], hp[len(hp)-1]) {
		bp, hp = bp[:len(bp)-1], hp[:len(hp)-1]
	}
	// Moving text across an interpolation can plan the same for one input.
	if _, template := unwrap(b.expr).(*hclsyntax.TemplateExpr); template && max(len(bp), len(hp)) > 1 {
		return false
	}
	if len(bp) != len(hp) {
		return all(bp, func(e hclsyntax.Expression) bool { return fixed(d.base, e) }) &&
			all(hp, func(e hclsyntax.Expression) bool { return fixed(d.head, e) })
	}
	for i := range bp {
		if !same(bp[i], hp[i]) && !compare(bp[i], hp[i], elem) {
			return false
		}
	}
	return true
}

// sameForm reports two expressions of one kind of node, parentheses aside.
func sameForm(x, y hclsyntax.Expression) bool {
	return fmt.Sprintf("%T", unwrap(x)) == fmt.Sprintf("%T", unwrap(y))
}

// parts returns the direct parts of an expression of a form that holds the
// value of every one of them, and false for any other. It is the closed list
// behind a covered argument: evaluated is not enough, since length([x]) and
// 0 * x evaluate x and drop it. No function and no operator is on it.
func parts(e hclsyntax.Expression) ([]hclsyntax.Expression, bool) {
	switch x := unwrap(e).(type) {
	case *hclsyntax.TupleConsExpr:
		return x.Exprs, true
	case *hclsyntax.ObjectConsExpr:
		out, keys := make([]hclsyntax.Expression, 0, 2*len(x.Items)), map[string]bool{}
		for _, it := range x.Items {
			// The last value of a key written twice hides the others.
			name, static := staticKey(it.KeyExpr)
			key := cty.StringVal(name).AsString() // normalized, as Terraform compares keys
			if !static || keys[key] {
				return nil, false
			}
			keys[key] = true
			out = append(out, it.KeyExpr, it.ValueExpr)
		}
		return out, true
	case *hclsyntax.TemplateExpr:
		// A directive is a conditional or a join among the parts; the source
		// range of one is not relied on, so it refuses the whole template.
		return x.Parts, !slices.ContainsFunc(x.Parts, func(p hclsyntax.Expression) bool {
			_, cond := p.(*hclsyntax.ConditionalExpr)
			_, join := p.(*hclsyntax.TemplateJoinExpr)
			return cond || join
		})
	case *hclsyntax.TemplateWrapExpr:
		return []hclsyntax.Expression{x.Wrapped}, true
	}
	return nil, false
}

// byKey returns the values of the parts of an object by their keys.
func byKey(ps []hclsyntax.Expression) map[string]hclsyntax.Expression {
	out := make(map[string]hclsyntax.Expression, len(ps)/2)
	for i := 0; i+1 < len(ps); i += 2 {
		name, _ := staticKey(ps[i]) // parts returns static keys only
		out[cty.StringVal(name).AsString()] = ps[i+1]
	}
	return out
}

func all(es []hclsyntax.Expression, is func(hclsyntax.Expression) bool) bool {
	return !slices.ContainsFunc(es, func(e hclsyntax.Expression) bool { return !is(e) })
}

// shown reports an expression whose value holds every part of it: a literal, a
// reference with no index, or a form of parts with only such parts. A local
// is read through its own expression in v; one the view cannot answer for,
// or of which only an attribute is read, is not.
func shown(v *view, e hclsyntax.Expression) bool {
	if x, ok := unwrap(e).(*hclsyntax.ScopeTraversalExpr); ok && x.Traversal.RootName() != "local" {
		return !slices.ContainsFunc(x.Traversal[1:], func(step hcl.Traverser) bool {
			_, attr := step.(hcl.TraverseAttr)
			return !attr
		})
	}
	return onlyParts(v, e, v.shownLocal, shown)
}

// fixed is shown for an expression that reads no input, no other object and
// nothing else a caller can change: literals, in place or behind whole locals.
func fixed(v *view, e hclsyntax.Expression) bool { return onlyParts(v, e, v.fixedLocal, fixed) }

// onlyParts is what shown and fixed share: a literal, a whole local that is, and
// a form of parts with only such parts.
func onlyParts(v *view, e hclsyntax.Expression, local func(string) bool, is func(*view, hclsyntax.Expression) bool) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.LiteralValueExpr, *hclsyntax.ObjectConsKeyExpr:
		return true // parts returns static keys only
	case *hclsyntax.ScopeTraversalExpr:
		name, ok := wholeRef(x, "local")
		return ok && local(name)
	}
	ps, ok := parts(e)
	return ok && all(ps, func(p hclsyntax.Expression) bool { return is(v, p) })
}

// wholeRef returns the name a reference to a whole local or variable reads.
func wholeRef(e hclsyntax.Expression, root string) (string, bool) {
	x, ok := unwrap(e).(*hclsyntax.ScopeTraversalExpr)
	if !ok || x.Traversal.RootName() != root || len(x.Traversal) != 2 {
		return "", false
	}
	a, ok := x.Traversal[1].(hcl.TraverseAttr)
	return a.Name, ok
}

// behind returns the expression behind a whole local, through every local on
// the way, or e itself.
func behind(v *view, e hclsyntax.Expression) hclsyntax.Expression {
	for range v.items {
		name, ok := wholeRef(e, "local")
		if !ok || v.unwalked || v.items["local."+name] == nil {
			break
		}
		e = v.items["local."+name].attr.Expr
	}
	return unwrap(e)
}

// keeps reports a head side that is a variable the change adds, whole, whose
// default is what the base side gives, null for a nil b: no caller of the base
// sets it, so none gets another value. Any other default refuses, since an
// example can set the variable to the old value and hide the new default.
func (d *decomposer) keeps(b, h *exprInfo) bool {
	def, ok := d.newDefault(behind(d.head, h.expr))
	if !ok {
		return false
	}
	was := cty.NullVal(cty.DynamicPseudoType)
	if b != nil {
		if was, ok = facts.Constant(behind(d.base, b.expr)); !ok {
			return false
		}
	}
	return def.IsNull() && was.IsNull() || def.Type().IsPrimitiveType() && def.RawEquals(was)
}

// newDefault returns the default of a variable the change adds, when e is that
// whole variable and its type leaves the default as written: null, a string,
// number or bool of the declared type, or a list or map.
func (d *decomposer) newDefault(e hclsyntax.Expression) (cty.Value, bool) {
	name, ok := wholeRef(e, "var")
	it := d.head.items["variable."+name]
	if !ok || it == nil || d.base.items["variable."+name] != nil || d.base.unwalked || d.head.unwalked || it.block.Body.Attributes["default"] == nil {
		return cty.NilVal, false
	}
	def, ok := facts.Constant(it.block.Body.Attributes["default"].Expr)
	if !ok || def.IsNull() {
		return def, ok
	}
	ty := cty.DynamicPseudoType
	if a := it.block.Body.Attributes["type"]; a != nil {
		if ty, ok = facts.TypeConstraint(a.Expr); !ok {
			return cty.NilVal, false
		}
	}
	if def.Type().IsPrimitiveType() {
		return def, ty == cty.DynamicPseudoType || ty.Equals(def.Type())
	}
	return def, ty == cty.DynamicPseudoType || ty.IsCollectionType()
}

// emptyByDefault reports a for_each that makes nothing while every variable the
// change adds has its default: such a variable, or a conditional its condition,
// a chain of && of them included, sends to an empty side.
func (d *decomposer) emptyByDefault(e hclsyntax.Expression) bool {
	e = behind(d.head, e)
	if c, ok := e.(*hclsyntax.ConditionalExpr); ok {
		made := madeSide(c)
		return made != nil && made == c.TrueResult && d.falseByDefault(c.Condition)
	}
	def, ok := d.newDefault(e)
	return ok && !def.IsNull() && !def.Type().IsPrimitiveType() && def.LengthInt() == 0
}

// falseByDefault reports a condition that is false for every caller of the
// base: a variable the change adds that is false by default, or a chain of &&
// of added variables, the first of which is. An input in the chain refuses: a
// caller can leave it null, which fails the plan.
func (d *decomposer) falseByDefault(e hclsyntax.Expression) bool {
	e = behind(d.head, e)
	if x, ok := e.(*hclsyntax.BinaryOpExpr); ok && x.Op == hclsyntax.OpLogicalAnd {
		def, added := d.newDefault(behind(d.head, x.RHS))
		return added && def.Type() == cty.Bool && !def.IsNull() && d.falseByDefault(x.LHS)
	}
	def, ok := d.newDefault(e)
	return ok && def.RawEquals(cty.False)
}

// shownLocal is shown for a local, fixedLocal is fixed for one and chainLocal
// is allTrue for one, each decided once per view.
func (v *view) shownLocal(name string) bool { return v.decide(v.shown, name, shown) }

func (v *view) fixedLocal(name string) bool { return v.decide(v.fixed, name, fixed) }

func (v *view) chainLocal(name string) bool { return v.decide(v.chain, name, allTrue) }

// decide answers is for the expression of a local and keeps the answer in
// known. A local still being decided, which is a cycle, is not.
func (v *view) decide(known map[string]bool, name string, is func(*view, hclsyntax.Expression) bool) bool {
	if answer, done := known[name]; done {
		return answer
	}
	it := v.items["local."+name]
	if it == nil || v.unwalked {
		return false
	}
	known[name] = false
	known[name] = is(v, it.attr.Expr)
	return known[name]
}

// neverNull reports an expression on the list of shown that has a value
// whatever its inputs: a literal, a template, a tuple or an object.
func neverNull(e hclsyntax.Expression) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.LiteralValueExpr:
		return !x.Val.IsNull()
	case *hclsyntax.TemplateExpr, *hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr:
		return true
	}
	return false
}
