package behaviour

import (
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// sweepableFuncs are the functions whose results the states of their inputs
// tell apart: none measures a string, matches a pattern, converts a value or
// computes a number, which would single out a value no literal of the text
// spells.
var sweepableFuncs = map[string]bool{
	"try": true, "can": true, "coalesce": true, "coalescelist": true, "compact": true, "concat": true,
	"distinct": true, "flatten": true, "join": true, "keys": true, "lower": true, "merge": true, "one": true,
	"tolist": true, "toset": true, "tostring": true, "trimprefix": true, "trimsuffix": true, "upper": true, "values": true,
}

// lookupFuncs are the functions that look one argument up among literals.
var lookupFuncs = map[string]bool{"contains": true, "lookup": true, "startswith": true, "endswith": true}

// sweepable reports a text whose values the L1 cases tell apart, so a change
// of it that no case shows is no change. Every node must be known to be so:
// a comparison, a map key and a looked up value are bare, a reference or a
// literal, since a computed one can equal a literal while no state does; an
// index is into an object, whose keys are states, and not into a list; and
// there is no arithmetic.
func sweepable(e hclsyntax.Expression) bool {
	ok := true
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		x, isExpr := n.(hclsyntax.Expression)
		if !isExpr {
			return nil
		}
		switch c := x.(type) {
		case *hclsyntax.LiteralValueExpr, *hclsyntax.ScopeTraversalExpr, *hclsyntax.ParenthesesExpr,
			*hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ConditionalExpr,
			*hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.ObjectConsKeyExpr,
			*hclsyntax.SplatExpr, *hclsyntax.AnonSymbolExpr, *hclsyntax.RelativeTraversalExpr:
		case *hclsyntax.UnaryOpExpr:
			ok = ok && c.Op == hclsyntax.OpLogicalNot
		case *hclsyntax.BinaryOpExpr:
			logical := c.Op == hclsyntax.OpLogicalAnd || c.Op == hclsyntax.OpLogicalOr
			ok = ok && (logical || slices.Contains(comparisons, c.Op) && bare(c.LHS) && bare(c.RHS))
		case *hclsyntax.IndexExpr:
			ok = ok && bare(c.Key) && isObject(c.Collection)
		case *hclsyntax.FunctionCallExpr:
			ok = ok && (sweepableFuncs[c.Name] || lookupFuncs[c.Name] && len(c.Args) > 1 && (bare(c.Args[0]) || !lookupText(c.Name)) && bare(c.Args[1]))
		default:
			ok = false
		}
		return nil
	})
	return ok
}

// lookupText reports a lookup function whose first argument is the string
// looked into, not a collection.
func lookupText(name string) bool { return name == "startswith" || name == "endswith" }

// bare reports a reference or a plain literal.
func bare(e hclsyntax.Expression) bool {
	switch c := unwrap(e).(type) {
	case *hclsyntax.LiteralValueExpr, *hclsyntax.ScopeTraversalExpr:
		return true
	case *hclsyntax.TemplateExpr:
		return c.IsStringLiteral()
	}
	return false
}

// isObject reports an object written out, or an index into one.
func isObject(e hclsyntax.Expression) bool {
	switch c := unwrap(e).(type) {
	case *hclsyntax.ObjectConsExpr:
		return true
	case *hclsyntax.IndexExpr:
		return isObject(c.Collection)
	}
	return false
}
