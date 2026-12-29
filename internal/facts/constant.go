package facts

import (
	"math/big"
	"regexp"
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Evaluation limits. None is near what a module writes.
const (
	// maxNumberBits bounds the binary exponent of a number literal, about 308
	// decimal digits. Printing a number in full takes work and memory in its
	// value, not its text: "${1e300000000}" is a string of that many digits.
	// A file that holds a larger one is refused as over a parser limit, so no
	// reader of a parsed file meets one.
	maxNumberBits = 1024
	// maxConstantBits bounds the exponents of all numbers in one constant, or
	// in all the defaults of one type constraint, summed, which bounds any
	// result of arithmetic on them.
	maxConstantBits = 1 << 18
	// maxTemplateDepth bounds templates inside templates, each of which copies
	// the text of those inside it. Nested directives open no bracket, so the
	// nesting limit of the parser does not count them.
	maxTemplateDepth = 8
)

// hugeNumberHint finds text that may be a number over maxNumberBits, in a
// string or a comment too: an exponent of four digits, or a long run of
// digits.
var hugeNumberHint = regexp.MustCompile(`[0-9][eE][+-]?[0-9]{3}|[0-9.]{300}`)

// mayHoldHugeNumber reports source text whose tokens holdsHugeNumber must
// check. It is false only when no token can be over the limit.
func mayHoldHugeNumber(src []byte) bool { return hugeNumberHint.Match(src) }

// holdsHugeNumber reports a number token over maxNumberBits.
func holdsHugeNumber(tokens hclsyntax.Tokens) bool {
	return slices.ContainsFunc(tokens, func(t hclsyntax.Token) bool {
		if t.Type != hclsyntax.TokenNumberLit || !hugeNumberHint.Match(t.Bytes) {
			return false
		}
		f, _, err := big.ParseFloat(string(t.Bytes), 10, 64, big.ToNearestEven)
		return err != nil || numberBits(f) > maxNumberBits
	})
}

// numberBits is the size of the binary exponent of f, over every limit for an
// infinity.
func numberBits(f *big.Float) int {
	if f.IsInf() {
		return maxConstantBits + 1
	}
	exp := f.MantExp(nil)
	return max(exp, -exp)
}

// Constant is the value of an expression that reads nothing and calls nothing,
// or false when it is anything else, does not evaluate or is not wholly known.
// Every evaluation of text from an input tree goes through it or
// TypeConstraint: the evaluator takes no deadline, so the expression is judged
// by its syntax first. A for expression or directive takes time exponential in
// its nesting.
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
	if !boundedDefaults(e) {
		return cty.NilType, false
	}
	ty, _, diags := typeexpr.TypeConstraintWithDefaults(e)
	return ty, !diags.HasErrors()
}

// boundedDefaults reports a type constraint whose optional() defaults are
// within the limits, one budget for them all.
func boundedDefaults(e hclsyntax.Expression) bool {
	var defaults []hclsyntax.Expression
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		if c, ok := n.(*hclsyntax.FunctionCallExpr); ok && len(c.Args) > 1 {
			defaults = append(defaults, c.Args[1:]...)
		}
		return nil
	})
	return boundedSyntax(defaults...)
}

// boundedSyntax reports expressions whose evaluation together takes work in
// proportion to their text: no reference, function call, for expression, splat
// or index, so each part is visited once; templates nested no deeper than
// maxTemplateDepth; numbers within the limits; and no string that arithmetic
// would read as a number, which no limit has seen.
func boundedSyntax(es ...hclsyntax.Expression) bool {
	w := &boundedWalk{ok: true}
	for _, e := range es {
		_ = hclsyntax.Walk(e, w) // the walker returns no diagnostics
	}
	return w.ok
}

type boundedWalk struct {
	ok                         bool
	bits, templates, operators int
}

// converts reports an operator that converts its operands: any but == and !=.
func converts(n hclsyntax.Node) bool {
	switch x := n.(type) {
	case *hclsyntax.UnaryOpExpr:
		return true
	case *hclsyntax.BinaryOpExpr:
		return x.Op != hclsyntax.OpEqual && x.Op != hclsyntax.OpNotEqual
	}
	return false
}

func (w *boundedWalk) Enter(n hclsyntax.Node) hcl.Diagnostics {
	if converts(n) {
		w.operators++
	}
	switch x := n.(type) {
	case *hclsyntax.LiteralValueExpr:
		v := x.Val
		if !v.IsKnown() || v.IsNull() {
			break
		}
		switch v.Type() {
		case cty.Number:
			b := numberBits(v.AsBigFloat())
			w.bits += b
			w.ok = w.ok && b <= maxNumberBits && w.bits <= maxConstantBits
		case cty.String:
			w.ok = w.ok && w.operators == 0
		}
	case *hclsyntax.TemplateExpr:
		w.templates++
		w.ok = w.ok && w.operators == 0 && w.templates <= maxTemplateDepth
	case *hclsyntax.TemplateWrapExpr, *hclsyntax.ParenthesesExpr, *hclsyntax.UnaryOpExpr, *hclsyntax.BinaryOpExpr,
		*hclsyntax.ConditionalExpr, *hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.ObjectConsKeyExpr:
	default:
		w.ok = false
	}
	return nil
}

func (w *boundedWalk) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if converts(n) {
		w.operators--
	}
	if _, ok := n.(*hclsyntax.TemplateExpr); ok {
		w.templates--
	}
	return nil
}
