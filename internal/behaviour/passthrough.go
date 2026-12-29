package behaviour

import (
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/schema"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// reasonPassThrough is the reason of a passThrough trigger whose sweep would
// otherwise decide it.
const reasonPassThrough = "an argument that starts to pass an existing variable changes what callers who set it get, so the sweep never verifies it by itself"

// passThrough reports an added argument passesNullVar routed to L1: no other
// unclassified change selects L1 alone.
func passThrough(t Trigger) bool {
	return t.BaseAbsent && t.Category == CatUnclassified && slices.Equal(t.Levels, []string{LevelL1})
}

// passesNullVar reports whether the value hx of the added argument at p is
// exactly var.<name> of a variable that is optional with a null default at
// both revisions, and whose every value converts to the attribute's type.
// The sweep then shows no difference for a caller who leaves it unset and
// one for every other. What the sweep cannot see keeps L4: an ephemeral
// value, which fails even when null, and a value the attribute's type
// refuses.
func (d *decomposer) passesNullVar(ctx *resourceCtx, p []string, hx *exprInfo) bool {
	st, ok := hx.expr.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(st.Traversal) != 2 || st.Traversal.RootName() != "var" {
		return false
	}
	attr, ok := st.Traversal[1].(hcl.TraverseAttr)
	if !ok || !nullVar(d.base, attr.Name) || !nullVar(d.head, attr.Name) {
		return false
	}
	o, f := d.c.schema.Lookup(schema.Query{Source: ctx.source, Type: ctx.typ, Path: p})
	if o != schema.Present || f.Attribute == nil || f.Attribute.AttributeType == cty.NilType {
		return false
	}
	from, to := varType(d.head.items["variable."+attr.Name].block), f.Attribute.AttributeType
	return !to.HasDynamicTypes() && (from.Equals(to) || convert.GetConversion(from, to) != nil)
}

// nullVar reports a variable of a fully walked view that optionalVar accepts
// and whose default is null.
func nullVar(v *view, name string) bool {
	it := v.items["variable."+name]
	if v.unwalked || it == nil || !optionalVar(it.block, it.src) {
		return false
	}
	val, ok := invariantDefault(it.block.Body.Attributes["default"].Expr, it.src)
	return ok && val.IsNull()
}

// varType is the type constraint of a variable block, dynamic when it has
// none.
func varType(b *hclsyntax.Block) cty.Type {
	a := b.Body.Attributes["type"]
	if a == nil {
		return cty.DynamicPseudoType
	}
	ty, _, diags := typeexpr.TypeConstraintWithDefaults(a.Expr)
	if diags.HasErrors() {
		return cty.DynamicPseudoType
	}
	return ty.WithoutOptionalAttributesDeep()
}
