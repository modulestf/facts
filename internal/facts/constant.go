package facts

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

const (
	// maxNumberLen bounds a number literal: its digits plus its exponent, so
	// "${1e300000000}", which prints that many digits, is over it. A file that
	// holds a longer one is refused as over a parser limit, so no reader of a
	// parsed file meets one. A module writes none near it.
	maxNumberLen = 300
	// maxTemplateDepth bounds templates inside templates, each of which copies
	// the text of those inside it. Nested directives open no bracket, so the
	// nesting limit of the parser does not count them.
	maxTemplateDepth = 8
)

// longNumberHint finds text that may be a number over maxNumberLen, in a
// string or a comment too: an exponent of three digits, or a run of digits
// that a shorter exponent could take over it.
var longNumberHint = regexp.MustCompile(`[0-9.][eE][+-]?[0-9]{3}|[0-9.]{200}`)

// mayHoldLongNumber reports source text whose tokens holdsLongNumber must
// check. It is false only when no token can be over the limit.
func mayHoldLongNumber(src []byte) bool { return longNumberHint.Match(src) }

// holdsLongNumber reports a number token over maxNumberLen.
func holdsLongNumber(tokens hclsyntax.Tokens) bool {
	return slices.ContainsFunc(tokens, func(t hclsyntax.Token) bool {
		return t.Type == hclsyntax.TokenNumberLit && longNumber(string(t.Bytes))
	})
}

// numberText matches a string a conversion reads as a number; p is a power of
// two.
var numberText = regexp.MustCompile(`^[+-]?[0-9.]+(?:[eEpP][+-]?[0-9]+)?$`)

// longNumber reports the text of a number over maxNumberLen.
func longNumber(text string) bool {
	digits, exponent, n := text, "", 0
	if i := strings.IndexAny(text, "eEpP"); i >= 0 {
		digits, exponent = text[:i], text[i+1:]
	}
	if exponent != "" {
		var err error
		if n, err = strconv.Atoi(exponent); err != nil {
			return true // it does not fit an int
		}
	}
	left := maxNumberLen - len(digits) // compared, not added: n may be the largest int
	return n > left || n < -left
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
// does not parse, or whose optional() default is no Constant or holds a string
// that reads as a number over maxNumberLen: reading the constraint evaluates
// the default and converts it to the type, which may print the number.
func TypeConstraint(e hclsyntax.Expression) (ty cty.Type, ok bool) {
	bounded := true
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		if c, ok := n.(*hclsyntax.FunctionCallExpr); ok && len(c.Args) > 1 {
			for _, a := range c.Args[1:] {
				v, known := Constant(a)
				bounded = bounded && known && cty.Walk(v, func(_ cty.Path, v cty.Value) (bool, error) {
					if v.Type() == cty.String && !v.IsNull() && numberText.MatchString(v.AsString()) && longNumber(v.AsString()) {
						return false, errors.New("a long number")
					}
					return true, nil
				}) == nil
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

// boundedSyntax reports an expression built of literals, templates nested no
// deeper than maxTemplateDepth, tuples, objects, conditionals, ==, != and !.
// There is no reference, call, for expression, splat or index, and no
// arithmetic but a minus sign before a number literal, so each part is
// visited once and no number is computed. A string that reads as a large number
// passes: only a conversion of the value would make it one.
func boundedSyntax(e hclsyntax.Expression) bool {
	w := &boundedWalk{ok: true}
	_ = hclsyntax.Walk(e, w) // the walker returns no diagnostics
	return w.ok
}

type boundedWalk struct {
	ok        bool
	templates int
}

func (w *boundedWalk) Enter(n hclsyntax.Node) hcl.Diagnostics {
	switch x := n.(type) {
	case *hclsyntax.TemplateExpr:
		w.templates++
		w.ok = w.ok && w.templates <= maxTemplateDepth
	case *hclsyntax.UnaryOpExpr:
		v, ok := x.Val.(*hclsyntax.LiteralValueExpr)
		w.ok = w.ok && (x.Op == hclsyntax.OpLogicalNot || ok && v.Val.Type() == cty.Number)
	case *hclsyntax.BinaryOpExpr:
		w.ok = w.ok && (x.Op == hclsyntax.OpEqual || x.Op == hclsyntax.OpNotEqual)
	case *hclsyntax.LiteralValueExpr, *hclsyntax.TemplateWrapExpr, *hclsyntax.ParenthesesExpr, *hclsyntax.ConditionalExpr,
		*hclsyntax.TupleConsExpr, *hclsyntax.ObjectConsExpr, *hclsyntax.ObjectConsKeyExpr:
	default:
		w.ok = false
	}
	return nil
}

func (w *boundedWalk) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if _, ok := n.(*hclsyntax.TemplateExpr); ok {
		w.templates--
	}
	return nil
}
