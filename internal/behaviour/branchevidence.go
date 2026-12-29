package behaviour

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Reasons a plan that shows an argument or a block does not cover the change
// to it. The trigger keeps L4, as with reasonBlock; covered refuses it.
const (
	reasonBranch   = "a part of the changed expression is not one Terraform always evaluates, and a plan does not show whether it ran"
	reasonBlockArg = "a plan names the block, which does not show that this argument of it had a value"
	// reasonWhole is followed by the part that decides it.
	reasonWhole = "a planned address does not show that every part of an added block ran: "
)

// uncoveredReasons are the reasons no plan covers a trigger.
var uncoveredReasons = []string{reasonBlock, reasonBranch, reasonBlockArg, reasonWhole}

// eagerFuncs are the functions whose every argument decides the result and
// is evaluated by each call. A function that picks among its arguments or
// elements (try, coalesce, lookup, element, slice, min), reads a template or
// a file, or is not known here, is not listed.
var eagerFuncs = map[string]bool{
	"abs": true, "base64decode": true, "base64encode": true, "base64sha256": true, "base64sha512": true, "basename": true,
	"ceil": true, "chomp": true, "cidrhost": true, "cidrnetmask": true, "cidrsubnet": true,
	"cidrsubnets": true, "compact": true, "concat": true, "distinct": true, "flatten": true,
	"floor": true, "format": true, "formatlist": true, "indent": true, "join": true,
	"jsondecode": true, "jsonencode": true, "keys": true, "length": true, "lower": true,
	"md5": true, "merge": true, "parseint": true, "replace": true, "reverse": true,
	"sha1": true, "sha256": true, "sha512": true, "sort": true, "split": true,
	"strrev": true, "substr": true, "title": true, "tobool": true, "tolist": true,
	"tomap": true, "tonumber": true, "toset": true, "tostring": true, "trim": true,
	"trimprefix": true, "trimspace": true, "trimsuffix": true, "upper": true, "urlencode": true,
	"values": true, "yamldecode": true, "yamlencode": true, "zipmap": true,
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
	case bx == nil && !eager(d.head, hx.expr) || bx != nil && !d.ran(bx, hx):
		return reasonBranch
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
			if dynamic && name == "for_each" && (bx == nil || eager(d.base, bx.expr)) && madeShown(d.head, hx.expr) {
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
// holds a dynamic block, a block that runs at apply, or an argument not always evaluated other than the count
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
			if !eager(d.head, e) {
				what = "the argument " + shortName(name) + " is not always evaluated"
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

// madeShown reports a count or for_each of which a planned instance shows
// every part ran: one that is always evaluated, or a conditional that makes nothing on
// its other side, whose condition is then known to be true or false whole.
func madeShown(v *view, e hclsyntax.Expression) bool {
	if eager(v, e) {
		return true
	}
	c, ok := unwrap(e).(*hclsyntax.ConditionalExpr)
	if !ok {
		return false
	}
	made := madeSide(c)
	if made == nil || !eager(v, made) {
		return false
	}
	if made == c.FalseResult {
		return eager(v, c.Condition)
	}
	return allTrue(v, c.Condition)
}

// allTrue reports a condition whose every part ran when it is true: a chain
// of && in place or behind a local, of parts always evaluated.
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
	return eager(v, e)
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

// ran reports a change of an expression that ran wherever its value is
// planned: every node from the root of each side to each changed part, and
// every node of that part, is one Terraform always evaluates. Two sides of
// one such form are compared part by part; text is compared by its bytes,
// since a comment sign in a template is text.
func (d *decomposer) ran(b, h *exprInfo) bool {
	bp, okB := parts(b.expr)
	hp, okH := parts(h.expr)
	if !okB || !okH || form(b.expr) != form(h.expr) {
		return eager(d.base, b.expr) && eager(d.head, h.expr)
	}
	// The bytes of a template's text can be those of an interpolation.
	same := func(x, y hclsyntax.Expression) bool {
		return fmt.Sprintf("%T", x) == fmt.Sprintf("%T", y) && bytes.Equal(x.Range().SliceBytes(b.src), y.Range().SliceBytes(h.src))
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[0], hp[0]) {
		bp, hp = bp[1:], hp[1:]
	}
	for len(bp) > 0 && len(hp) > 0 && same(bp[len(bp)-1], hp[len(hp)-1]) {
		bp, hp = bp[:len(bp)-1], hp[:len(hp)-1]
	}
	if len(bp) != len(hp) {
		return !slices.ContainsFunc(bp, func(e hclsyntax.Expression) bool { return !eager(d.base, e) }) &&
			!slices.ContainsFunc(hp, func(e hclsyntax.Expression) bool { return !eager(d.head, e) })
	}
	for i := range bp {
		if !same(bp[i], hp[i]) && !d.ran(&exprInfo{bp[i], b.src}, &exprInfo{hp[i], h.src}) {
			return false
		}
	}
	return true
}

// form names what an expression with parts is: two of one form are compared
// part by part.
func form(e hclsyntax.Expression) string {
	switch x := unwrap(e).(type) {
	case *hclsyntax.FunctionCallExpr:
		return "call " + coreName(x.Name)
	case *hclsyntax.BinaryOpExpr:
		return fmt.Sprintf("operator %p", x.Op)
	case *hclsyntax.UnaryOpExpr:
		return fmt.Sprintf("operator %p", x.Op)
	default:
		return fmt.Sprintf("%T", x)
	}
}

// parts returns the direct parts of an expression of a form that evaluates
// every one of them, and false for any other: the closed list of the forms a
// plan shows the whole of.
func parts(e hclsyntax.Expression) ([]hclsyntax.Expression, bool) {
	switch x := unwrap(e).(type) {
	case *hclsyntax.TupleConsExpr:
		return x.Exprs, true
	case *hclsyntax.ObjectConsExpr:
		out := make([]hclsyntax.Expression, 0, 2*len(x.Items))
		for _, it := range x.Items {
			if _, static := staticKey(it.KeyExpr); !static {
				return nil, false
			}
			out = append(out, it.KeyExpr, it.ValueExpr)
		}
		return out, true
	case *hclsyntax.FunctionCallExpr:
		return x.Args, eagerFuncs[coreName(x.Name)] && !x.ExpandFinal
	case *hclsyntax.BinaryOpExpr:
		return []hclsyntax.Expression{x.LHS, x.RHS}, x.Op != hclsyntax.OpLogicalAnd && x.Op != hclsyntax.OpLogicalOr
	case *hclsyntax.UnaryOpExpr:
		return []hclsyntax.Expression{x.Val}, true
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

// coreName is a function name without the namespace of the functions
// Terraform itself defines.
func coreName(name string) string { return strings.TrimPrefix(name, "core::") }

// eager reports an expression Terraform evaluates whole: a literal, a
// reference with no index, or a form of parts with only such parts. A local
// is read through its own expression in v; one the view cannot answer for,
// or of which only an attribute is read, is not.
func eager(v *view, e hclsyntax.Expression) bool {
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
		return len(x.Traversal) == 2 && v.eagerLocal(attrName(x.Traversal[1]))
	}
	ps, ok := parts(e)
	return ok && !slices.ContainsFunc(ps, func(p hclsyntax.Expression) bool { return !eager(v, p) })
}

// eagerLocal is eager for a local and chainLocal is allTrue for one, each
// decided once per view.
func (v *view) eagerLocal(name string) bool { return v.decide(v.eager, name, eager) }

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
