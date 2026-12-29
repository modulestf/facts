package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// inlined is the text of a local with the locals it reads in place, or a
// refusal, which a local still being resolved (a cycle) also is.
type inlined struct {
	text string
	ok   bool
}

// inlineLocals returns x with every reference to a local of the module
// replaced by the local's own expression in the view v of the same revision,
// through locals that read locals. The L1 sweep has states for a variable or
// a resource reference and none for a local. ok is false, and x stands as it
// is, when the result would not mean the same or could
// not be swept: a directory with a file the view does not hold, a local that
// is missing or in a cycle, a heredoc, a for expression whose names could
// capture a reference, an impure function, a computed constant, whose value
// is no literal of the text and so no case, or a text over maxExprBytes.
func inlineLocals(v *view, x *exprInfo) (*exprInfo, bool) {
	if v.unwalked {
		return nil, false
	}
	text, ok := inlineText(v, x)
	if !ok {
		return nil, false
	}
	src := []byte(text)
	e, diags := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	if diags.HasErrors() {
		return nil, false
	}
	out := &exprInfo{e, src}
	if !isPure(out) || !varsNamed(out) || holdsComputedConstant(e) {
		return nil, false
	}
	return out, true
}

// holdsComputedConstant reports a part of e that reads nothing and is no
// plain literal, tuple or object of them, such as "${"app"}-prod" once a
// local is in place.
func holdsComputedConstant(e hclsyntax.Expression) bool {
	found := false
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		x, ok := n.(hclsyntax.Expression)
		if !ok || len(x.Variables()) > 0 {
			return nil
		}
		switch c := x.(type) {
		case *hclsyntax.LiteralValueExpr, *hclsyntax.ParenthesesExpr, *hclsyntax.TupleConsExpr,
			*hclsyntax.ObjectConsExpr, *hclsyntax.ObjectConsKeyExpr, *hclsyntax.AnonSymbolExpr:
		case *hclsyntax.RelativeTraversalExpr:
			// An attribute of a splat's element reads what the splat reads.
			_, element := c.Source.(*hclsyntax.AnonSymbolExpr)
			found = found || !element
		case *hclsyntax.TemplateExpr:
			found = found || !c.IsStringLiteral()
		default:
			found = true
		}
		return nil
	})
	return found
}

func readsLocal(e hclsyntax.Expression) bool {
	return slices.ContainsFunc(e.Variables(), func(tr hcl.Traversal) bool { return tr.RootName() == "local" })
}

// localText is the text of a local with its own locals in place, resolved
// once per view.
func (v *view) localText(name string) inlined {
	if r, done := v.inlined[name]; done {
		return r
	}
	v.inlined[name] = inlined{}
	it := v.items["local."+name]
	if it == nil {
		return inlined{}
	}
	text, ok := inlineText(v, &exprInfo{it.attr.Expr, it.src})
	if ok && !selfContained(it.attr.Expr) {
		text = "(" + text + ")"
	}
	r := inlined{text, ok}
	v.inlined[name] = r
	return r
}

// inlineText is the source of x with its local references replaced, at most
// maxExprBytes of it.
func inlineText(v *view, x *exprInfo) (string, bool) {
	text := x.text()
	if len(text) > maxExprBytes || strings.Contains(text, "<<") {
		return "", false
	}
	type cut struct {
		from, to int
		text     string
	}
	var cuts []cut
	ok := true
	start := x.expr.Range().Start.Byte
	_ = hclsyntax.VisitAll(x.expr, func(n hclsyntax.Node) hcl.Diagnostics {
		if !ok {
			return nil
		}
		switch e := n.(type) {
		case *hclsyntax.ForExpr:
			ok = false
		case *hclsyntax.ScopeTraversalExpr:
			if e.Traversal.RootName() != "local" {
				break
			}
			if len(e.Traversal) < 2 {
				ok = false
				break
			}
			r := v.localText(attrName(e.Traversal[1]))
			ok = r.ok
			cuts = append(cuts, cut{e.Traversal[0].SourceRange().Start.Byte - start, e.Traversal[1].SourceRange().End.Byte - start, r.text})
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
		b.WriteString(text[at:c.from])
		b.WriteString(c.text)
		at = c.to
		if b.Len() > maxExprBytes {
			return "", false
		}
	}
	b.WriteString(text[at:])
	return b.String(), b.Len() <= maxExprBytes
}

// selfContained reports an expression that needs no parentheses wherever a
// reference may stand: a call, a reference or a quoted template. A number
// needs them: 1 before .0 would read as 1.0.
func selfContained(e hclsyntax.Expression) bool {
	switch e.(type) {
	case *hclsyntax.FunctionCallExpr, *hclsyntax.ScopeTraversalExpr,
		*hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ParenthesesExpr:
		return true
	}
	return false
}

// inlinePair inlines the locals of both sides of a change, each from its own
// revision, and returns the sides as they are when either refuses. A side
// that reads no local stands as it is. Two sides that then differ must both
// be sweepable, else the sweep could miss what differs; differ is set when
// they do and a local was put in place.
func inlinePair(v [2]*view, b, h *exprInfo) (ib, ih *exprInfo, differ bool) {
	if b == nil || h == nil || !readsLocal(b.expr) && !readsLocal(h.expr) {
		return b, h, false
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
		return b, h, false
	}
	differ = ib.key() != ih.key()
	if differ && (!sweepable(ib.expr) || !sweepable(ih.expr)) {
		return b, h, false
	}
	return ib, ih, differ
}
