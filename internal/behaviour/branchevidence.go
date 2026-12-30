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
	reasonNotShown = "a part of the changed expression can be missing from the value it gives, and a plan does not show whether it is used"
	reasonBlockArg = "a plan names the block, which does not show that this argument of it had a value"
	// reasonWhole is followed by the part that decides it.
	reasonWhole = "a planned address does not show that every part of an added block is used: "
)

// uncoveredReasons are the reasons no plan covers a trigger.
var uncoveredReasons = []string{reasonBlock, reasonNotShown, reasonBlockArg, reasonWhole}

// showsArg returns why a planned value of an argument does not show that its
// change is used, or "". nested is set for an argument inside a block, which the
// plan record does not name: its own block is made, but it may be null, and
// a removed one leaves no name.
func (d *decomposer) showsArg(bx, hx *exprInfo, nested bool) string {
	switch {
	case hx == nil && nested:
		return reasonBlockArg
	case hx == nil:
		return ""
	case bx == nil && !shown(d.head, hx.expr) || bx != nil && !d.used(bx, hx):
		return reasonNotShown
	case nested && !neverNull(hx.expr):
		return reasonBlockArg
	}
	return ""
}

// showsBlock is showsArg for every change in a block a plan shows was made
// (planShowsBlock). b is nil for a block the change adds: it is new as a
// whole, so an argument of it that is null there is no change to a caller.
func (d *decomposer) showsBlock(bsrc, hsrc []byte, b, h *hclsyntax.Block) string {
	side := func(b *hclsyntax.Body, name string, src []byte) *exprInfo {
		if b == nil || b.Attributes[name] == nil {
			return nil
		}
		return &exprInfo{b.Attributes[name].Expr, src}
	}
	var walk func(bb, hb *hclsyntax.Body, dynamic bool) string
	walk = func(bb, hb *hclsyntax.Body, dynamic bool) string {
		if bb != nil {
			for _, name := range sortedAttrNames(bb) {
				if hb.Attributes[name] == nil {
					return reasonBlockArg
				}
			}
		}
		for _, name := range sortedAttrNames(hb) {
			bx, hx := side(bb, name, bsrc), side(hb, name, hsrc)
			if bx != nil && bx.key() == hx.key() {
				continue
			}
			// Only for a block the change adds: a caller whose inputs make
			// nothing of a block the base has loses it, which no plan of an
			// example that makes it shows.
			if dynamic && name == "for_each" && bb == nil && madeShown(d.head, hx.expr) {
				continue
			}
			if why := d.showsArg(bx, hx, bb != nil && (!dynamic || name != "for_each")); why != "" {
				return why
			}
		}
		if bb != nil && len(bb.Blocks) != len(hb.Blocks) {
			return reasonBlock
		}
		for i, nb := range hb.Blocks {
			var in *hclsyntax.Body
			if bb != nil {
				if bb.Blocks[i].Type != nb.Type || !slices.Equal(bb.Blocks[i].Labels, nb.Labels) {
					return reasonBlock
				}
				in = bb.Blocks[i].Body
			}
			if why := walk(in, nb.Body, false); why != "" {
				return why
			}
		}
		return ""
	}
	return walk(bodyOf(b), h.Body, h.Type == "dynamic")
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

// used reports a change of an expression that is in its value wherever that is
// planned: every node from the root of each side to each changed part, and
// every node of that part, is on the list of parts. Two sides of one form are
// compared part by part; text is compared by its bytes, since a comment sign
// in a template is text. An empty string or a null in place of an input can
// mean unset to a provider, and an example that leaves the input unset plans
// the same before and after, so it is not.
func (d *decomposer) used(b, h *exprInfo) bool {
	if v, ok := facts.Constant(h.expr); ok && (v.IsNull() || v.RawEquals(cty.StringVal(""))) && !isLiteral(b) {
		return false
	}
	bp, okB := parts(b.expr)
	hp, okH := parts(h.expr)
	if !okB || !okH || !sameForm(b.expr, h.expr) {
		return shown(d.base, b.expr) && shown(d.head, h.expr)
	}
	// The bytes of a template's text can be those of an interpolation.
	same := func(x, y hclsyntax.Expression) bool {
		return sameForm(x, y) && bytes.Equal(x.Range().SliceBytes(b.src), y.Range().SliceBytes(h.src))
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[0], hp[0]) {
		bp, hp = bp[1:], hp[1:]
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[len(bp)-1], hp[len(hp)-1]) {
		bp, hp = bp[:len(bp)-1], hp[:len(hp)-1]
	}
	if len(bp) != len(hp) {
		return !slices.ContainsFunc(bp, func(e hclsyntax.Expression) bool { return !shown(d.base, e) }) &&
			!slices.ContainsFunc(hp, func(e hclsyntax.Expression) bool { return !shown(d.head, e) })
	}
	for i := range bp {
		if !same(bp[i], hp[i]) && !d.used(&exprInfo{bp[i], b.src}, &exprInfo{hp[i], h.src}) {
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

// shown reports an expression whose value holds every part of it: a literal, a
// reference with no index, or a form of parts with only such parts. A local
// is read through its own expression in v; one the view cannot answer for,
// or of which only an attribute is read, is not.
func shown(v *view, e hclsyntax.Expression) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.LiteralValueExpr, *hclsyntax.ObjectConsKeyExpr:
		return true // parts returns static keys only
	case *hclsyntax.ScopeTraversalExpr:
		for _, step := range x.Traversal[1:] {
			if _, attr := step.(hcl.TraverseAttr); !attr {
				return false
			}
		}
		if x.Traversal.RootName() != "local" {
			return true
		}
		return len(x.Traversal) == 2 && v.shownLocal(attrName(x.Traversal[1]))
	}
	ps, ok := parts(e)
	return ok && !slices.ContainsFunc(ps, func(p hclsyntax.Expression) bool { return !shown(v, p) })
}

// shownLocal is shown for a local and chainLocal is allTrue for one, each
// decided once per view.
func (v *view) shownLocal(name string) bool { return v.decide(v.shown, name, shown) }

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
