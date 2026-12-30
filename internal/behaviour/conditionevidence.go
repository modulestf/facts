package behaviour

import (
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/modulestf/facts/internal/facts"
)

const reasonCondition = "an unchanged module condition may read this argument and fail for another caller"

type conditionKey struct{ owner, kind, expr string }

type conditionExpr struct {
	owner *item
	expr  hclsyntax.Expression
}

// conditions indexes the assertions Terraform evaluates with this module.
// Test runs live outside its .tf files. Compare the condition itself, since
// its owner or its error message can change without changing the predicate.
func conditions(v *view) map[conditionKey]conditionExpr {
	out := map[conditionKey]conditionExpr{}
	for _, it := range v.items {
		if it.block == nil {
			continue
		}
		add := func(b *hclsyntax.Block) {
			if e := conditionOf(b, it.src); e != nil {
				out[conditionKey{it.addr, b.Type, e.key()}] = conditionExpr{it, e.expr}
			}
		}
		for _, b := range it.block.Body.Blocks {
			switch {
			case b.Type == "lifecycle":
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

// checkConditions starts at unchanged conditions in every module, including
// unchanged callers and callees. Keep the two call graphs separate: the same
// condition can read different objects after a call or local changes.
func (c *classifier) checkConditions(specs []spec) {
	candidate := func(s spec) bool {
		return s.res != nil && s.reason == "" && !s.forEachOnly && slices.Contains(levelsOf[s.cat], LevelL4)
	}
	if !slices.ContainsFunc(specs, candidate) {
		return
	}
	base, head := c.conditionModules(c.base, 0), c.conditionModules(c.head, 1)
	for dir, b := range base {
		h := head[dir]
		if b == nil || h == nil {
			continue
		}
		after := conditions(h.v)
		for k, before := range conditions(b.v) {
			if a, ok := after[k]; ok {
				b.walk(before.expr, before.owner)
				h.walk(a.expr, a.owner)
			}
		}
	}
	for i := range specs {
		s := &specs[i]
		if !candidate(*s) {
			continue
		}
		dir := path.Dir(s.file)
		top, _, _ := strings.Cut(strings.TrimPrefix(s.attr, "dynamic."), ".")
		for _, w := range []*conditionWalker{base[dir], head[dir]} {
			if w == nil || w.reads[conditionRead{}] || w.reads[conditionRead{s.addr, ""}] || w.reads[conditionRead{s.addr, top}] {
				s.reason = reasonCondition
			}
		}
	}
}

// A condition reads a call argument through var in the child, and an
// output through module in the parent. Bind both directions before walking.
// All calls of a module share its definitions, so each read reaches every
// caller that supplies the variable.
type conditionInput struct {
	caller *conditionWalker
	call   *item
	arg    *hclsyntax.Attribute
}

func (c *classifier) conditionModules(tree *facts.Tree, side int) map[string]*conditionWalker {
	modules := map[string]*conditionWalker{}
	opaque := false
	for _, p := range tree.Paths {
		dir := path.Dir(p)
		if !isConfigName(p) {
			if !ignoredName(path.Base(p)) && (strings.HasSuffix(p, ".tf.json") || strings.HasSuffix(p, ".tofu") || strings.HasSuffix(p, ".tofu.json")) {
				opaque = true
			}
			continue
		}
		if _, seen := modules[dir]; seen {
			continue
		}
		v := c.views[dir][side]
		if v == nil {
			v, _, _ = buildView(tree, dir, c.lim)
		}
		if v == nil {
			opaque = true
			modules[dir] = nil
			continue
		}
		modules[dir] = &conditionWalker{v: v, reads: map[conditionRead]bool{}, done: map[hclsyntax.Node]bool{},
			children: map[string]*conditionWalker{}, inputs: map[string][]conditionInput{}}
	}
	for dir, w := range modules {
		if w == nil {
			continue
		}
		for _, it := range w.v.items {
			if it.kind != itemModule {
				continue
			}
			src, known := conditionSource(dir, it.block.Body)
			if !known {
				opaque = true
			}
			child := modules[src]
			w.children[it.addr] = child
			if child != nil {
				for name, arg := range it.block.Body.Attributes {
					child.inputs[name] = append(child.inputs[name], conditionInput{w, it, arg})
				}
			}
		}
	}
	for _, w := range modules {
		if w == nil {
			continue
		}
		if w.v.unwalked {
			w.unknown()
		}
		if opaque {
			// A caller we cannot inspect could name any exported value.
			w.output("")
		}
		for addr, child := range w.children {
			if child == nil {
				// No fetched modules: any input may reach a condition.
				call := w.v.items[addr]
				for name, arg := range call.block.Body.Attributes {
					switch name {
					case "source", "version", "providers", "depends_on", "count", "for_each":
						continue
					}
					w.follow(arg, call)
				}
			}
		}
	}
	return modules
}

// Resolve only literal local sources in the tree. Never follow a path on
// the host or download a module.
func conditionSource(dir string, b *hclsyntax.Body) (string, bool) {
	if a := b.Attributes["source"]; a != nil {
		if v, ok := facts.Constant(a.Expr); ok && v.Type() == cty.String && !v.IsNull() {
			src := strings.ReplaceAll(v.AsString(), `\`, "/")
			if strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") {
				return path.Join(dir, src), true
			}
			return "", true // a known external source
		}
	}
	return "", false
}

type conditionWalker struct {
	v          *view
	reads      map[conditionRead]bool
	done       map[hclsyntax.Node]bool
	children   map[string]*conditionWalker
	inputs     map[string][]conditionInput
	allOutputs bool
}

func (w *conditionWalker) input(name string) {
	bindings := w.inputs[name]
	delete(w.inputs, name)
	for _, b := range bindings {
		b.caller.follow(b.arg, b.call)
	}
}

func (w *conditionWalker) unknown() {
	if w.reads[conditionRead{}] {
		return
	}
	w.reads[conditionRead{}] = true
	for name := range w.inputs {
		w.input(name)
	}
}

func (w *conditionWalker) output(name string) {
	if name == "" { // A splat, an index or a whole module can select any output.
		if w.allOutputs {
			return
		}
		w.allOutputs = true
		for _, it := range w.v.items {
			if it.kind == itemOutput {
				w.output(it.block.Labels[0])
			}
		}
		return
	}
	if it := w.v.items["output."+name]; it != nil {
		if a := it.block.Body.Attributes["value"]; a != nil {
			w.follow(a, it)
			return
		}
	}
	w.unknown()
}

func (w *conditionWalker) follow(a hclsyntax.Node, owner *item) {
	if complete, seen := w.done[a]; seen {
		if !complete { // a cycle
			w.unknown()
		}
		return
	}
	w.done[a] = false
	switch n := a.(type) {
	case *hclsyntax.Attribute:
		w.walk(n.Expr, owner)
	case *hclsyntax.Body:
		// A computed result or an indirect selection can depend on any
		// argument of the object, including one in a nested block.
		for _, attr := range n.Attributes {
			w.follow(attr, owner)
		}
		for _, b := range n.Blocks {
			if b.Type != "lifecycle" {
				w.follow(b.Body, owner)
			}
		}
	}
	w.done[a] = true
}

func (w *conditionWalker) walk(e hclsyntax.Expression, owner *item) {
	for _, tr := range e.Variables() {
		root := tr.RootName()
		var obj *item
		var steps hcl.Traversal
		switch root {
		case "path", "terraform":
			continue
		case "var":
			if name := firstAttr(tr[1:]); name != "" {
				w.input(name)
			} else {
				w.unknown()
			}
			continue
		case "module":
			if firstAttr(tr[1:]) == "" {
				w.unknown()
				for _, child := range w.children {
					if child != nil {
						child.output("")
					}
				}
				continue
			}
			addr := "module." + firstAttr(tr[1:])
			if child := w.children[addr]; child != nil {
				child.output(firstAttr(tr[2:]))
			} else if w.v.items[addr] == nil {
				w.unknown()
			}
			continue
		case "count", "each":
			// count.index itself is an ordinal, but the count expression
			// decides whether a failing instance exists at all.
			name := "count"
			if root == "each" {
				name = "for_each"
			}
			if owner != nil && owner.block.Body.Attributes[name] != nil {
				w.follow(owner.block.Body.Attributes[name], owner)
			} else {
				w.unknown()
			}
			continue
		case "local":
			it := w.v.items["local."+firstAttr(tr[1:])]
			if it == nil {
				w.unknown()
			} else {
				w.follow(it.attr, nil)
			}
			continue
		case "self":
			obj = owner
			steps = tr[1:]
		case "data":
			if len(tr) >= 3 {
				obj = w.v.items["data."+attrName(tr[1])+"."+attrName(tr[2])]
				steps = tr[3:]
			}
		default:
			tr = facts.Unaliased(tr)
			if len(tr) >= 2 {
				obj = w.v.items["resource."+tr.RootName()+"."+attrName(tr[1])]
				steps = tr[2:]
			}
		}
		if obj == nil || obj.block == nil {
			w.unknown()
			continue
		}
		// An index or splat can hide which attribute is read.
		name := firstAttr(steps)
		if a := obj.block.Body.Attributes[name]; a != nil {
			w.reads[conditionRead{obj.addr, name}] = true
			w.follow(a, obj)
		} else {
			w.reads[conditionRead{obj.addr, ""}] = true
			w.follow(obj.block.Body, obj)
		}
	}
}

func firstAttr(steps hcl.Traversal) string {
	if len(steps) == 0 {
		return ""
	}
	return attrName(steps[0])
}
