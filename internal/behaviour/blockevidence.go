package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/hclnorm"
)

// Reasons a plan does not cover a changed block. The plan record names the
// top-level block types a resource has an element of, not the block that made
// the element nor the blocks inside it. The trigger keeps L4, since a host
// can hold other evidence of its plans; covered refuses it.
const (
	reasonSharedBlock  = "another block of the resource makes the same block type, and a plan does not show which one made it"
	reasonInnerDynamic = "the change is in a dynamic block inside another block, and a plan does not show whether it made a block"
)

// blockReason is why no plan covers a change to the block group k, or "".
// bl and hl are the blocks the trigger stands for, hg every group of the
// head body, and nested is set inside another block.
func blockReason(bsrc, hsrc []byte, k string, bl, hl []*hclsyntax.Block, hg map[string][]*hclsyntax.Block, kind string, nested bool) string {
	typ, dynamic := strings.CutPrefix(k, "dynamic.")
	if !nested && (dynamic || kind == KindRemoved) {
		writers := len(hg[typ]) + len(hg["dynamic."+typ])
		if kind != KindRemoved {
			writers-- // the changed block itself
		}
		if writers > 0 {
			return reasonSharedBlock
		}
	}
	if nested && dynamic || !slices.Equal(innerDynamics(bl, bsrc), innerDynamics(hl, hsrc)) {
		return reasonInnerDynamic
	}
	return ""
}

// innerDynamics lists the outermost dynamic blocks inside each block, with
// the position and the path of block types each is at.
func innerDynamics(blocks []*hclsyntax.Block, src []byte) []string {
	var out []string
	var walk func(b *hclsyntax.Body, at string)
	walk = func(b *hclsyntax.Body, at string) {
		for _, nb := range b.Blocks {
			if nb.Type == "dynamic" {
				out = append(out, at+hclnorm.Key(nb.Range().SliceBytes(src), true))
				continue
			}
			walk(nb.Body, at+nb.Type+"\x00")
		}
	}
	for i, b := range blocks {
		walk(b.Body, strings.Repeat("\x01", i))
	}
	return out
}
