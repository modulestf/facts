package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// reasonDiffers is the reason of a trigger whose sweep leaves no difference
// unexplained and whose two texts are not the same.
const reasonDiffers = "the two expressions differ, and sampled inputs can miss an input for which their values do, so the sweep never verifies the change by itself"

// inconclusive returns why a sweep of t, whatever it shows, does not decide
// it, or "" when it does. The cases are samples: a value, a conversion, a
// failure or a sensitive mark that none of them has may tell the two sides
// apart. So only two changes pass: one whose expressions are the same token
// by token, over variables of the same types, and a local or the value of an
// output that the change adds, which has nothing at the base to differ from.
func inconclusive(t Trigger) string {
	added := t.ChangeKind == KindAdded && t.Category == CatLocalsOutputs && t.BaseExpr == nil && t.HeadExpr != nil &&
		(strings.HasPrefix(deref(t.Address), "local.") || deref(t.Attribute) == "value")
	retyped := slices.ContainsFunc(t.ReferencedInputs, func(in Input) bool { return in.TypeChanged })
	b, h := parseSide(t.BaseExpr), parseSide(t.HeadExpr)
	if added || !retyped && b != nil && h != nil && b.key() == h.key() {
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
