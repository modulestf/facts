package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/hclnorm"
	"github.com/zclconf/go-cty/cty"
)

// Reasons a plan that shows an argument or a block does not cover the change
// to it. The trigger keeps L4, as with reasonBlock; covered refuses it.
const (
	reasonBranch   = "the changed part of an expression is in a branch, or holds one, and a plan does not show which side ran"
	reasonBlockArg = "a plan names the block, which does not show that this argument of it had a value"
	// reasonWhole is followed by the part that decides it.
	reasonWhole = "a planned address does not show that every part of an added block ran: "
)

// uncoveredReasons are the reasons no plan covers a trigger.
var uncoveredReasons = []string{reasonBlock, reasonBranch, reasonBlockArg, reasonWhole}

// branchFuncs return one of their arguments, or a value only some inputs
// reach.
var branchFuncs = map[string]bool{
	"try": true, "can": true, "coalesce": true, "coalescelist": true, "lookup": true, "element": true, "one": true,
}

// showsArg returns why a planned value of an argument does not show its
// change ran, or "". nested is set for an argument inside a block, which the
// plan record does not name: its own block is made, but it may be null, and
// a removed one leaves no name.
func (d *decomposer) showsArg(bx, hx *exprInfo, nested bool) string {
	switch {
	case hx == nil && nested:
		return reasonBlockArg
	case hx == nil:
		return ""
	case bx == nil && holdsBranch(d.head, hx.expr) || bx != nil && d.changesBranch(bx, hx):
		return reasonBranch
	case nested && !neverNull(hx.expr):
		return reasonBlockArg
	}
	return ""
}

// showsBlock is showsArg for every change in a block a plan shows was made
// (planShowsBlock). b is nil for a block the change adds: it is new as a
// whole, so an argument of it that is null there is no change to a caller.
//
// A dynamic block inside it makes elements of the block, never the block, so
// it cannot stand in for it: the planned element is made by the block itself,
// and Terraform evaluates every argument of the content, and of the static
// blocks in it, for each element. An edit there ran, provided the inner
// dynamic blocks and the values the block hands them are the same.
func (d *decomposer) showsBlock(bsrc, hsrc []byte, b, h *hclsyntax.Block) string {
	side := func(b *hclsyntax.Body, name string, src []byte) *exprInfo {
		if b == nil || b.Attributes[name] == nil {
			return nil
		}
		return &exprInfo{b.Attributes[name].Expr, src}
	}
	if holdsDynamic(h) && (b == nil || h.Type == "dynamic" && withoutAttr(b.Body, "", bsrc, false) != withoutAttr(h.Body, "", hsrc, false)) {
		return reasonBlock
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
			if dynamic && name == "for_each" && (bx == nil || !holdsBranch(d.base, bx.expr)) && madeShown(d.head, hx.expr) {
				continue
			}
			if why := d.showsArg(bx, hx, bb != nil && !(dynamic && name == "for_each")); why != "" {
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
				if nb.Type == "dynamic" {
					if hclnorm.Key(bb.Blocks[i].Range().SliceBytes(bsrc), true) != hclnorm.Key(nb.Range().SliceBytes(hsrc), true) {
						return reasonBlock
					}
					continue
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
// module call the change adds does not show that all of it ran, or "": it
// holds a dynamic block, or an argument with a branch other than the count
// or for_each the planned instance decides.
func (d *decomposer) showsWhole(h *hclsyntax.Block) string {
	what := ""
	var walk func(b *hclsyntax.Body, top bool)
	walk = func(b *hclsyntax.Body, top bool) {
		for _, name := range sortedAttrNames(b) {
			e := b.Attributes[name].Expr
			if what != "" || top && (name == "count" || name == "for_each") && madeShown(d.head, e) {
				continue
			}
			if holdsBranch(d.head, e) {
				what = "the argument " + shortName(name) + " holds a branch"
			}
		}
		for _, nb := range b.Blocks {
			switch {
			case what != "":
				return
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

// madeShown reports a count or for_each of which a planned instance shows
// every part ran: one with no branch, or a conditional that makes nothing on
// its other side, whose condition is then known to be true or false whole.
func madeShown(v *view, e hclsyntax.Expression) bool {
	if !holdsBranch(v, e) {
		return true
	}
	c, ok := unwrap(e).(*hclsyntax.ConditionalExpr)
	if !ok {
		return false
	}
	made := madeSide(c)
	if made == nil || holdsBranch(v, made) {
		return false
	}
	if made == c.FalseResult {
		return !holdsBranch(v, c.Condition)
	}
	return allTrue(v, c.Condition, map[string]bool{})
}

// allTrue reports a condition whose every part ran when it is true: a chain
// of && in place or behind a local, with no other branch in it.
func allTrue(v *view, e hclsyntax.Expression, seen map[string]bool) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd {
			return allTrue(v, x.LHS, seen) && allTrue(v, x.RHS, seen)
		}
	case *hclsyntax.ScopeTraversalExpr:
		if x.Traversal.RootName() != "local" || len(x.Traversal) != 2 || v.unwalked {
			break
		}
		name := attrName(x.Traversal[1])
		it := v.items["local."+name]
		if it == nil || seen[name] {
			return false
		}
		seen[name] = true
		return allTrue(v, it.attr.Expr, seen)
	}
	return !holdsBranch(v, e)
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

// changesBranch reports a change that is inside a part of an expression only
// some inputs reach, or that adds, removes or replaces one. Two expressions
// of one form that evaluates every part are compared part by part.
func (d *decomposer) changesBranch(b, h *exprInfo) bool {
	bp, hp, ok := evaluated(b.expr, h.expr)
	if !ok {
		return holdsBranch(d.base, b.expr) || holdsBranch(d.head, h.expr)
	}
	same := func(x, y hclsyntax.Expression) bool {
		return (&exprInfo{x, b.src}).key() == (&exprInfo{y, h.src}).key()
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[0], hp[0]) {
		bp, hp = bp[1:], hp[1:]
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[len(bp)-1], hp[len(hp)-1]) {
		bp, hp = bp[:len(bp)-1], hp[:len(hp)-1]
	}
	if len(bp) != len(hp) {
		return slices.ContainsFunc(bp, func(e hclsyntax.Expression) bool { return holdsBranch(d.base, e) }) ||
			slices.ContainsFunc(hp, func(e hclsyntax.Expression) bool { return holdsBranch(d.head, e) })
	}
	for i := range bp {
		if !same(bp[i], hp[i]) && d.changesBranch(&exprInfo{bp[i], b.src}, &exprInfo{hp[i], h.src}) {
			return true
		}
	}
	return false
}

// evaluated returns the parts of two expressions of one form when Terraform
// evaluates every part of it: a call of one function that is no branchFuncs,
// an operator that is not && or ||, a tuple, an object or a template.
func evaluated(b, h hclsyntax.Expression) (bp, hp []hclsyntax.Expression, ok bool) {
	b, h = unwrap(b), unwrap(h)
	switch x := b.(type) {
	case *hclsyntax.FunctionCallExpr:
		if y, is := h.(*hclsyntax.FunctionCallExpr); is && x.Name == y.Name && x.ExpandFinal == y.ExpandFinal && !branchFuncs[x.Name] {
			return x.Args, y.Args, true
		}
	case *hclsyntax.BinaryOpExpr:
		if y, is := h.(*hclsyntax.BinaryOpExpr); is && x.Op == y.Op && !logical(x) {
			return []hclsyntax.Expression{x.LHS, x.RHS}, []hclsyntax.Expression{y.LHS, y.RHS}, true
		}
	case *hclsyntax.TupleConsExpr:
		if y, is := h.(*hclsyntax.TupleConsExpr); is {
			return x.Exprs, y.Exprs, true
		}
	case *hclsyntax.ObjectConsExpr:
		if y, is := h.(*hclsyntax.ObjectConsExpr); is {
			return objectParts(x), objectParts(y), true
		}
	case *hclsyntax.TemplateExpr:
		if y, is := h.(*hclsyntax.TemplateExpr); is {
			return x.Parts, y.Parts, true
		}
	}
	return nil, nil, false
}

func objectParts(o *hclsyntax.ObjectConsExpr) []hclsyntax.Expression {
	out := make([]hclsyntax.Expression, 0, 2*len(o.Items))
	for _, it := range o.Items {
		out = append(out, it.KeyExpr, it.ValueExpr)
	}
	return out
}

func logical(b *hclsyntax.BinaryOpExpr) bool {
	return b.Op == hclsyntax.OpLogicalAnd || b.Op == hclsyntax.OpLogicalOr
}

// holdsBranch reports an expression with a part only some inputs reach, in
// it or behind a local it reads in the view v. A local the view cannot
// answer for counts as one.
func holdsBranch(v *view, e hclsyntax.Expression) bool {
	seen := map[string]bool{}
	var holds func(e hclsyntax.Expression) bool
	holds = func(e hclsyntax.Expression) bool {
		found := false
		_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
			if found {
				return nil
			}
			switch x := n.(type) {
			case *hclsyntax.ConditionalExpr, *hclsyntax.ForExpr, *hclsyntax.SplatExpr:
				found = true
			case *hclsyntax.FunctionCallExpr:
				found = branchFuncs[x.Name]
			case *hclsyntax.BinaryOpExpr:
				found = logical(x)
			case *hclsyntax.IndexExpr:
				st, ok := unwrap(x.Collection).(*hclsyntax.ScopeTraversalExpr)
				found = ok && st.Traversal.RootName() == "local" || writtenHere(x.Collection)
			case *hclsyntax.RelativeTraversalExpr:
				found = writtenHere(x.Source)
			case *hclsyntax.ScopeTraversalExpr:
				if x.Traversal.RootName() != "local" {
					break
				}
				if len(x.Traversal) < 2 || v.unwalked {
					found = true
					break
				}
				name := attrName(x.Traversal[1])
				if seen[name] {
					break
				}
				seen[name] = true
				it := v.items["local."+name]
				found = it == nil || holds(it.attr.Expr)
			}
			return nil
		})
		return found
	}
	return holds(e)
}

// writtenHere reports a tuple or object in place, of which an index picks one
// element.
func writtenHere(e hclsyntax.Expression) bool {
	switch unwrap(e).(type) {
	case *hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr:
		return true
	}
	return false
}

// neverNull reports an expression that has a value whatever its inputs: a
// literal, a template, a tuple, an object, a comparison or arithmetic.
func neverNull(e hclsyntax.Expression) bool {
	switch x := unwrap(e).(type) {
	case *hclsyntax.LiteralValueExpr:
		return !x.Val.IsNull()
	case *hclsyntax.TemplateExpr, *hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.BinaryOpExpr, *hclsyntax.UnaryOpExpr:
		return true
	}
	return false
}
