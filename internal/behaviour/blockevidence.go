package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfjson "github.com/hashicorp/terraform-json"

	"github.com/modulestf/facts/internal/schema"
)

// reasonBlock is why no plan covers a changed block. The plan record names
// the top-level block types a resource has an element of, not the block that
// made the element nor the blocks inside it. The trigger keeps L4, since a
// host can hold other evidence of its plans; covered refuses it.
const reasonBlock = "a plan names the block types a resource has, which does not show that this block was made"

const reasonSiblings = "a set can merge equal blocks for the example and keep them separate for another caller"

// mayMerge reports a group of static blocks whose distinct elements can
// depend on the caller. A dynamic sibling can make any number of elements.
// Without a stable schema only a lone block or all literals rule this out.
func (c *classifier) mayMerge(ctx *resourceCtx, path []string, bg, hg map[string][]*hclsyntax.Block) bool {
	k := path[len(path)-1]
	dynamic := len(bg["dynamic."+k])+len(hg["dynamic."+k])+len(bg["_"])+len(hg["_"]) > 0
	if !dynamic && len(bg[k]) <= 1 && len(hg[k]) <= 1 {
		return false
	}
	if !ctx.requirementChanged {
		_, f := c.schema.Lookup(schema.Query{Source: ctx.source, DataSource: ctx.mode == itemData, Type: ctx.typ, Path: path})
		if f.BlockType != nil {
			switch f.BlockType.NestingMode {
			case tfjson.SchemaNestingModeList, tfjson.SchemaNestingModeMap:
				return false
			}
		}
	}
	return dynamic || slices.ContainsFunc(bg[k], variableBlock) || slices.ContainsFunc(hg[k], variableBlock)
}

func variableBlock(b *hclsyntax.Block) bool {
	if b.Type == "dynamic" {
		return true
	}
	for _, a := range b.Body.Attributes {
		if !isLiteral(&exprInfo{expr: a.Expr}) {
			return true
		}
	}
	return slices.ContainsFunc(b.Body.Blocks, variableBlock)
}

// planShowsBlock reports whether a planned element of its type can only come
// from the block group k, one block at the head and the same one, or none, at
// the base. bg and hg are the block groups of the resource at each revision.
// It is false when either revision writes the type as the other kind too, has
// a "_" block, whose content Terraform reads as the resource's own, or has a
// dynamic block inside the block.
func planShowsBlock(bg, hg map[string][]*hclsyntax.Block, k string) bool {
	other, dynamic := strings.CutPrefix(k, "dynamic.")
	if !dynamic {
		other = "dynamic." + k
	}
	bl, hl := bg[k], hg[k]
	return len(hl) == 1 && len(bl) <= 1 && len(bg[other])+len(hg[other])+len(bg["_"])+len(hg["_"]) == 0 &&
		!slices.ContainsFunc(slices.Concat(bl, hl), holdsDynamic)
}

// holdsDynamic reports a dynamic block at any depth inside b.
func holdsDynamic(b *hclsyntax.Block) bool {
	return slices.ContainsFunc(b.Body.Blocks, func(nb *hclsyntax.Block) bool { return nb.Type == "dynamic" || holdsDynamic(nb) })
}

// overrideName reports a file Terraform or OpenTofu merges into the other
// files of its directory: override or *_override before any extension.
func overrideName(name string) bool {
	for _, ext := range []string{".tf", ".tf.json", ".tofu", ".tofu.json"} {
		if stem, ok := strings.CutSuffix(name, ext); ok && (stem == "override" || strings.HasSuffix(stem, "_override")) {
			return true
		}
	}
	return false
}
