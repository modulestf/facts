package facts

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// maxNumberBits bounds the binary exponents of all the numbers in one
// expression, summed, which bounds any result of arithmetic on them. A
// template prints a number in full, so "${1e300000000}" would build a string
// of that many digits.
const maxNumberBits = 1 << 18

// Constant is the value of an expression that reads nothing and calls nothing,
// or false when it is anything else, does not evaluate or is not wholly known.
// Every evaluation of text from an input tree goes through it or
// TypeConstraint: the evaluator takes no deadline, so the expression is judged
// by its syntax first. A for expression or directive takes time exponential in its nesting.
func Constant(e hclsyntax.Expression) (cty.Value, bool) {
	if !boundedSyntax(e) {
		return cty.NilVal, false
	}
	v, diags := e.Value(nil)
	if diags.HasErrors() || !v.IsWhollyKnown() {
		return cty.NilVal, false
	}
	return v, true
}

// TypeConstraint reads a variable's type constraint. ok is false for one that
// does not parse, or whose optional() default is no Constant: reading the
// constraint evaluates it.
func TypeConstraint(e hclsyntax.Expression) (ty cty.Type, ok bool) {
	bounded := true
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		if c, isCall := n.(*hclsyntax.FunctionCallExpr); isCall && len(c.Args) > 1 {
			for _, a := range c.Args[1:] {
				bounded = bounded && boundedSyntax(a)
			}
		}
		return nil
	})
	if !bounded {
		return cty.NilType, false
	}
	ty, _, diags := typeexpr.TypeConstraintWithDefaults(e)
	return ty, !diags.HasErrors()
}

// boundedSyntax reports an expression with no reference, function call, for
// expression or splat, whose evaluation visits each part once, and whose
// numbers stay within maxNumberBits.
func boundedSyntax(e hclsyntax.Expression) bool {
	ok, bits := true, 0
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		switch x := n.(type) {
		case *hclsyntax.LiteralValueExpr:
			if v := x.Val; v.Type() == cty.Number && v.IsKnown() && !v.IsNull() {
				f := v.AsBigFloat()
				exp := f.MantExp(nil) // 0 for an infinity, which a larger literal reads as
				bits += max(exp, -exp)
				ok = ok && !f.IsInf() && bits <= maxNumberBits
			}
		case *hclsyntax.TemplateExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ParenthesesExpr,
			*hclsyntax.UnaryOpExpr, *hclsyntax.BinaryOpExpr, *hclsyntax.ConditionalExpr,
			*hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.ObjectConsKeyExpr,
			*hclsyntax.IndexExpr, *hclsyntax.RelativeTraversalExpr:
		default:
			ok = false
		}
		return nil
	})
	return ok
}
