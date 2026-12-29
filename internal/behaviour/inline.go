package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// maxInlineDepth caps the chain of locals one reference may resolve through.
const maxInlineDepth = 8

// inlineLocals returns x with every reference to a local of the module
// replaced by the local's own expression in the view v of the same revision,
// through locals that read locals. The L1 sweep has states for a variable or
// a resource reference and none for a local. ok is false, and x stands as it
// is, when it reads no local or the result would not mean the same or could
// not be swept: a local the view does not hold, a chain over maxInlineDepth
// (a cycle among them), a heredoc, a for expression whose names could
// capture a reference, an impure function, or a text over maxExprBytes.
func inlineLocals(v *view, x *exprInfo) (*exprInfo, bool) {
	if v == nil || x == nil || !readsLocal(x.expr) {
		return nil, false
	}
	text, ok := inlineText(v, x, maxInlineDepth)
	if !ok || len(text) > maxExprBytes {
		return nil, false
	}
	src := []byte(text)
	e, diags := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	if diags.HasErrors() {
		return nil, false
	}
	out := &exprInfo{e, src}
	if readsLocal(e) || !isPure(out) || !varsNamed(out) {
		return nil, false
	}
	return out, true
}

func readsLocal(e hclsyntax.Expression) bool {
	return slices.ContainsFunc(e.Variables(), func(tr hcl.Traversal) bool { return tr.RootName() == "local" })
}

// inlineText is the source of x with its local references replaced.
func inlineText(v *view, x *exprInfo, depth int) (string, bool) {
	text := x.text()
	if depth == 0 || strings.Contains(text, "<<") {
		return "", false
	}
	if !readsLocal(x.expr) {
		return text, true
	}
	type cut struct {
		from, to int
		text     string
	}
	var cuts []cut
	ok := true
	start := x.expr.Range().Start.Byte
	_ = hclsyntax.VisitAll(x.expr, func(n hclsyntax.Node) hcl.Diagnostics {
		switch e := n.(type) {
		case *hclsyntax.ForExpr:
			ok = false
		case *hclsyntax.ScopeTraversalExpr:
			if e.Traversal.RootName() != "local" {
				break
			}
			if len(e.Traversal) < 2 || attrName(e.Traversal[1]) == "" {
				ok = false
				break
			}
			it := v.items["local."+attrName(e.Traversal[1])]
			if it == nil {
				ok = false
				break
			}
			def, good := inlineText(v, &exprInfo{it.attr.Expr, it.src}, depth-1)
			if !good || len(def) > maxExprBytes {
				ok = false
				break
			}
			if !selfContained(it.attr.Expr) {
				def = "(" + def + ")"
			}
			cuts = append(cuts, cut{e.Traversal[0].SourceRange().Start.Byte - start, e.Traversal[1].SourceRange().End.Byte - start, def})
		}
		return nil
	})
	if !ok {
		return "", false
	}
	slices.SortFunc(cuts, func(a, b cut) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for _, c := range cuts {
		if c.from < at || c.to > len(text) {
			return "", false
		}
		b.WriteString(text[at:c.from])
		b.WriteString(c.text)
		at = c.to
		if b.Len() > maxExprBytes {
			return "", false
		}
	}
	b.WriteString(text[at:])
	return b.String(), true
}

// selfContained reports an expression that needs no parentheses wherever a
// reference may stand: a call, a reference, a literal or a quoted template.
func selfContained(e hclsyntax.Expression) bool {
	switch e.(type) {
	case *hclsyntax.FunctionCallExpr, *hclsyntax.ScopeTraversalExpr, *hclsyntax.LiteralValueExpr,
		*hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ParenthesesExpr:
		return true
	}
	return false
}

// inlinePair inlines the locals of both sides of a change, each from its own
// revision, and returns the sides as they are when either refuses. A side
// that reads no local stands as it is.
func inlinePair(v [2]*view, b, h *exprInfo) (*exprInfo, *exprInfo) {
	if b == nil || h == nil {
		return b, h
	}
	one := func(v *view, x *exprInfo) (*exprInfo, bool) {
		if !readsLocal(x.expr) {
			return x, true
		}
		return inlineLocals(v, x)
	}
	ib, okB := one(v[0], b)
	ih, okH := one(v[1], h)
	if !okB || !okH {
		return b, h
	}
	return ib, ih
}
