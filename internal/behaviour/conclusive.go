package behaviour

import (
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// reasonDiffers is the reason of a trigger whose sweep leaves no difference
// unexplained and whose two texts are not the same, or that has only one.
const reasonDiffers = "the change has no two expressions that are the same, and sampled inputs can miss an input for which the values differ, so the sweep never verifies it by itself"

// inconclusive returns why a sweep of t, whatever it shows, does not decide
// it, or "" when it does. The cases are samples: a value, a conversion, a
// failure or a sensitive mark that none of them has may tell the two sides
// apart. So only a change whose expressions are the same token by token, over
// variables of the same types, passes.
func inconclusive(t Trigger) string {
	retyped := slices.ContainsFunc(t.ReferencedInputs, func(in Input) bool { return in.TypeChanged })
	b, h := parseSide(t.BaseExpr), parseSide(t.HeadExpr)
	if !retyped && b != nil && h != nil && b.key() == h.key() {
		return ""
	}
	return reasonDiffers
}

// parseSide parses one side of a trigger, or returns nil when it has none or
// one that does not parse.
func parseSide(text *string) *exprInfo {
	if text == nil {
		return nil
	}
	src := []byte(*text)
	e, diags := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	if diags.HasErrors() {
		return nil
	}
	return &exprInfo{e, src}
}
