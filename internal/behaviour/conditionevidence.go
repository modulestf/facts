package behaviour

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/modulestf/facts/internal/facts"
)

const reasonCondition = "an unchanged condition or a call to an unavailable module may depend on this block"

type planBlock struct{ dir, addr string }
type conditionKey struct {
	owner      planBlock
	kind, expr string
}

// Keep edges from a block to its dependencies. One walk from all condition
// owners then answers which changed blocks can reach any of them, including
// over cycles. A provider can compute one attribute from its siblings.
type conditionGraph struct {
	tree       *facts.Tree
	seen       map[string]bool
	deps       map[planBlock][]planBlock
	conditions map[conditionKey]bool
	calls      map[planBlock]string
	opaque     bool
	limit      string
}

func newConditionGraph(t *facts.Tree) *conditionGraph {
	return &conditionGraph{
		tree: t, seen: map[string]bool{}, deps: map[planBlock][]planBlock{},
		conditions: map[conditionKey]bool{}, calls: map[planBlock]string{},
	}
}

func ignoredCaller(dir string) bool {
	for part := range strings.SplitSeq(dir, "/") {
		switch part {
		case "examples", "tests", "wrappers":
			return true
		}
	}
	return false
}

// The read-site scan already parses the tree. Retain the edges, not the ASTs.
func (g *conditionGraph) file(p string, body *hclsyntax.Body, err error) {
	g.seen[p] = true
	dir := path.Dir(p)
	if err != nil || body == nil || overrideName(path.Base(p)) {
		g.calls[planBlock{dir, ""}] = ""
		if !ignoredCaller(dir) {
			g.opaque = true
		}
		if facts.IsLimitError(err) {
			g.limit = LimitParser
		}
		return
	}
	if _, ok := g.deps[planBlock{dir, ""}]; !ok {
		g.deps[planBlock{dir, ""}] = nil
	}
	for _, b := range body.Blocks {
		name := strings.Join(b.Labels, ".")
		addr := b.Type + "." + name
		switch b.Type {
		case "locals":
			for name, a := range b.Body.Attributes {
				k := planBlock{dir, "local." + name}
				g.add(k)
				g.refs(k, a.Expr, nil, false)
			}
			continue
		case "resource":
			addr = name
		case "variable":
			addr = "var." + name
		case "module", "output", "check", "ephemeral", "data":
		case "provider":
			if a := b.Body.Attributes["alias"]; a != nil {
				addr += "." + hcl.ExprAsKeyword(a.Expr)
			}
		default:
			continue
		}
		k := planBlock{dir, addr}
		g.add(k)
		if b.Type == "module" {
			// A reference to module.x can read any output. The child's
			// existence depends only on the call, never on its outputs.
			call := planBlock{dir, "@" + addr}
			g.deps[k] = append(g.deps[k], call)
			if !ignoredCaller(dir) {
				src, ok := conditionSource(dir, b.Body)
				g.calls[call] = src
				if !ok {
					g.opaque = true
				}
			}
			k = call
		}
		if b.Type == "output" {
			out := planBlock{dir, "@outputs"}
			g.deps[out] = append(g.deps[out], k)
		}
		add := func(c *hclsyntax.Block) {
			if e := conditionOf(c, g.tree.Entries[p].Data); e != nil {
				g.conditions[conditionKey{k, c.Type, e.key()}] = true
			}
		}
		for _, c := range b.Body.Blocks {
			switch {
			case c.Type == "lifecycle":
				for _, a := range c.Body.Blocks {
					if a.Type == "precondition" || a.Type == "postcondition" {
						add(a)
					}
				}
			case b.Type == "variable" && c.Type == "validation", b.Type == "check" && c.Type == "assert", b.Type == "output" && c.Type == "precondition":
				add(c)
			case b.Type == "check" && c.Type == "data":
				// A check-scoped data source is part of the check itself.
				g.add(planBlock{dir, "data." + strings.Join(c.Labels, ".")})
			}
		}
		g.body(k, b, nil)
	}
}

func (g *conditionGraph) add(k planBlock) {
	all := planBlock{k.dir, ""}
	g.deps[all] = append(g.deps[all], k)
	if _, ok := g.deps[k]; !ok {
		g.deps[k] = nil
	}
}

func (g *conditionGraph) body(k planBlock, b *hclsyntax.Block, scope []string) {
	inner := scope
	if b.Type == "dynamic" && len(b.Labels) == 1 {
		name := b.Labels[0]
		if a := b.Body.Attributes["iterator"]; a != nil {
			name = hcl.ExprAsKeyword(a.Expr)
		}
		inner = append(scope, name)
	}
	for name, a := range b.Body.Attributes {
		if b.Type == "variable" && name == "type" || b.Type == "dynamic" && name == "iterator" || b.Type == "provider" && name == "alias" {
			continue
		}
		active := scope
		if b.Type == "dynamic" && name == "labels" {
			active = inner
		}
		provider := b.Type == "module" && name == "providers" || (b.Type == "resource" || b.Type == "data" || b.Type == "ephemeral") && name == "provider"
		g.refs(k, a.Expr, active, provider)
	}
	for _, c := range b.Body.Blocks {
		g.body(k, c, inner)
	}
}

func (g *conditionGraph) refs(k planBlock, e hclsyntax.Expression, scope []string, provider bool) {
	for _, tr := range e.Variables() {
		root := tr.RootName()
		if slices.Contains(scope, root) {
			continue
		}
		switch root {
		case "each", "count", "self", "path", "terraform":
			continue
		}
		tr = facts.Unaliased(tr)
		addr := tr.RootName()
		if len(tr) > 1 {
			addr += "." + attrName(tr[1])
		}
		if (root == "data" || root == "ephemeral") && len(tr) > 2 {
			addr += "." + attrName(tr[2])
		}
		if provider {
			addr = "provider." + addr
		}
		g.deps[k] = append(g.deps[k], planBlock{k.dir, addr})
	}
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

// An incomplete scan can leave files after a malformed or unsupported one.
// Only those files still need parsing. An unreadable caller could consume
// any exported value.
func (g *conditionGraph) finish(lim facts.Limits) {
	for _, p := range g.tree.Paths {
		if g.seen[p] {
			continue
		}
		name := path.Base(p)
		if ignoredName(name) {
			continue
		}
		e := g.tree.Entries[p]
		switch {
		case isConfigName(p) && e.Kind == facts.KindFile:
			b, err := facts.ParseBodyOnly(p, e.Data, lim)
			g.file(p, b, err)
		case isConfigName(p), strings.HasSuffix(p, ".tf.json"), strings.HasSuffix(p, ".tofu"), strings.HasSuffix(p, ".tofu.json"):
			g.file(p, nil, nil)
			if e.Kind == facts.KindOversize {
				g.limit = LimitFileSize
			}
		}
	}
}

// All blocks in a child depend on its call, including the count or
// for_each that creates the instance. A module reference can consume any
// output. Share the edges through one node per directory in each direction.
func (g *conditionGraph) affected(other *conditionGraph) map[planBlock]bool {
	var todo []planBlock
	for key := range g.conditions {
		if other.conditions[key] {
			todo = append(todo, key.owner)
		}
	}
	for call, child := range g.calls {
		if _, ok := g.deps[planBlock{child, ""}]; child == "" || !ok {
			todo = append(todo, call)
			continue
		}
		parents := planBlock{child, "@calls"}
		g.deps[parents] = append(g.deps[parents], call)
		ref := planBlock{call.dir, strings.TrimPrefix(call.addr, "@")}
		g.deps[ref] = append(g.deps[ref], planBlock{child, "@outputs"})
	}
	if g.opaque {
		for k := range g.deps {
			if k.addr == "@outputs" {
				todo = append(todo, k)
			}
		}
	}
	seen := map[planBlock]bool{}
	for len(todo) > 0 {
		k := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[k] {
			continue
		}
		seen[k] = true
		deps, ok := g.deps[k]
		if !ok && (k.addr == "@outputs" || !strings.HasPrefix(k.addr, "@") && !strings.HasPrefix(k.addr, "provider.")) {
			// An unresolved name could read any block in its directory.
			todo = append(todo, planBlock{k.dir, ""})
		}
		todo = append(todo, deps...)
		todo = append(todo, planBlock{k.dir, "@calls"})
	}
	return seen
}

func (c *classifier) checkConditions(specs []spec) {
	candidate := func(s spec) bool {
		return s.res != nil && s.reason == "" && !s.forEachOnly && slices.Contains(levelsOf[s.cat], LevelL4)
	}
	if !slices.ContainsFunc(specs, candidate) {
		return
	}
	b, h := c.sites.graphs[0], c.sites.graphs[1]
	b.finish(c.lim)
	h.finish(c.lim)
	before, after := b.affected(h), h.affected(b)
	for i, s := range specs {
		if !candidate(s) {
			continue
		}
		k := planBlock{path.Dir(s.file), s.addr}
		if before[k] || after[k] || b.limit != "" || h.limit != "" {
			specs[i].reason = reasonCondition
			specs[i].limit = cmp.Or(b.limit, h.limit)
		}
	}
}
