package behaviour

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"github.com/modulestf/facts/internal/facts"
)

const reasonCondition = "an unchanged module condition may read this argument and fail for another caller"

type conditionKey struct{ owner, kind, expr string }

// conditions indexes the assertions Terraform evaluates with this module.
// Test runs live outside its .tf files. Compare the condition itself, since
// its owner or its error message can change without changing the predicate.
func conditions(v *view) map[conditionKey]hclsyntax.Expression {
	out := map[conditionKey]hclsyntax.Expression{}
	for _, it := range v.items {
		if it.block == nil {
			continue
		}
		add := func(b *hclsyntax.Block) {
			if e := conditionOf(b, it.src); e != nil {
				out[conditionKey{it.addr, b.Type, e.key()}] = e.expr
			}
		}
		for _, b := range it.block.Body.Blocks {
			switch {
			case (it.kind == itemResource || it.kind == itemData) && b.Type == "lifecycle":
				for _, c := range b.Body.Blocks {
					if c.Type == "precondition" || c.Type == "postcondition" {
						add(c)
					}
				}
			case it.kind == itemOutput && b.Type == "precondition",
				it.kind == itemVariable && b.Type == "validation",
				it.block.Type == "check" && b.Type == "assert":
				add(b)
			}
		}
	}
	return out
}

// A missing attribute means the entire object. A missing address means an
// indirect read that cannot be narrowed to one object.
type conditionRead struct{ addr, attr string }

func (d *decomposer) checkConditions() {
	reads := map[conditionRead]bool{}
	// A configuration file outside the view may hold a condition of its own.
	if d.base.unwalked || d.head.unwalked {
		reads[conditionRead{}] = true
	}
	before, after := conditions(d.base), conditions(d.head)
	base := conditionWalker{d.base, reads, map[hclsyntax.Node]bool{}}
	head := conditionWalker{d.head, reads, map[hclsyntax.Node]bool{}}
	for k, b := range before {
		if h := after[k]; h != nil {
			base.walk(b, k.owner)
			head.walk(h, k.owner)
		}
	}
	for i := range d.out {
		s := &d.out[i]
		if s.res == nil || s.reason != "" || s.forEachOnly || !slices.Contains(levelsOf[s.cat], LevelL4) {
			continue
		}
		top, _, _ := strings.Cut(strings.TrimPrefix(s.attr, "dynamic."), ".")
		if reads[conditionRead{}] || reads[conditionRead{s.addr, ""}] || reads[conditionRead{s.addr, top}] {
			s.reason = reasonCondition
		}
	}
}

// Visit each definition once per revision. The same condition can read
// different arguments through a local whose definition changed.
type conditionWalker struct {
	v     *view
	reads map[conditionRead]bool
	done  map[hclsyntax.Node]bool
}

func (w *conditionWalker) follow(a hclsyntax.Node) {
	if complete, seen := w.done[a]; seen {
		if !complete { // a cycle
			w.reads[conditionRead{}] = true
		}
		return
	}
	w.done[a] = false
	switch n := a.(type) {
	case *hclsyntax.Attribute:
		w.walk(n.Expr, "")
	case *hclsyntax.Body:
		// A computed result or an indirect selection can depend on any
		// argument of the object, including one in a nested block.
		for _, attr := range n.Attributes {
			w.follow(attr)
		}
		for _, b := range n.Blocks {
			if b.Type != "lifecycle" {
				w.follow(b.Body)
			}
		}
	}
	w.done[a] = true
}

func (w *conditionWalker) walk(e hclsyntax.Expression, self string) {
	for _, tr := range e.Variables() {
		root := tr.RootName()
		var obj *item
		var steps hcl.Traversal
		switch root {
		case "var", "path", "terraform":
			continue
		case "local":
			it := w.v.items["local."+firstAttr(tr[1:])]
			if it == nil {
				w.reads[conditionRead{}] = true
			} else {
				w.follow(it.attr)
			}
			continue
		case "self":
			obj = w.v.items["resource."+self]
			if obj == nil {
				obj = w.v.items[self] // data source
			}
			steps = tr[1:]
		default:
			tr = facts.Unaliased(tr)
			n, prefix := 2, "resource."
			if root == "data" {
				n, prefix = 3, ""
			}
			if len(tr) >= n {
				key := prefix + tr.RootName()
				for _, step := range tr[1:n] {
					key += "." + attrName(step)
				}
				obj, steps = w.v.items[key], tr[n:]
			}
		}
		if obj == nil || obj.block == nil {
			w.reads[conditionRead{}] = true
			continue
		}
		// An index or splat can hide which attribute is read.
		name := firstAttr(steps)
		if a := obj.block.Body.Attributes[name]; a != nil {
			w.reads[conditionRead{obj.addr, name}] = true
			w.follow(a)
		} else {
			w.reads[conditionRead{obj.addr, ""}] = true
			w.follow(obj.block.Body)
		}
	}
}

func firstAttr(steps hcl.Traversal) string {
	if len(steps) == 0 {
		return ""
	}
	return attrName(steps[0])
}
