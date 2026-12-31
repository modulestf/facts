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
	opaque     map[planBlock]string       // unreadable callers and their sole limit, if any
	providers  map[string]map[string]bool // directories configuring each provider name
}

func newConditionGraph(t *facts.Tree) *conditionGraph {
	return &conditionGraph{
		tree: t, seen: map[string]bool{}, deps: map[planBlock][]planBlock{},
		conditions: map[conditionKey]bool{}, calls: map[planBlock]string{},
		opaque: map[planBlock]string{}, providers: map[string]map[string]bool{},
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
	all := planBlock{dir, ""}
	if _, ok := g.deps[all]; !ok {
		g.deps[all] = nil
	}
	if err != nil || body == nil || overrideName(path.Base(p)) {
		limit := ""
		switch {
		case overrideName(path.Base(p)):
		case facts.IsLimitError(err):
			limit = LimitParser
		case g.tree.Entries[p].Kind == facts.KindOversize:
			limit = LimitFileSize
		}
		recordCause(g.opaque, all, limit)
		return
	}
	for _, b := range body.Blocks {
		name := strings.Join(b.Labels, ".")
		addr := b.Type + "." + name
		switch b.Type {
		case "locals":
			for name, a := range b.Body.Attributes {
				k := planBlock{dir, "local." + name}
				g.add(k)
				g.refs(k, a.Expr, nil)
			}
			continue
		case "resource":
			addr = name
		case "variable":
			addr = "var." + name
		case "module", "output", "check", "ephemeral", "data":
		case "provider":
			if g.providers[name] == nil {
				g.providers[name] = map[string]bool{}
			}
			g.providers[name][dir] = true
			if a := b.Body.Attributes["alias"]; a != nil {
				addr += "." + aliasName(a, g.tree.Entries[p].Data)
			} else {
				defaults := planBlock{dir, "@defaults"}
				g.deps[defaults] = append(g.deps[defaults], planBlock{dir, addr})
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
			src, ok := conditionSource(dir, b.Body)
			g.calls[call] = src
			if !ok {
				g.opaque[call] = ""
			}
			if b.Body.Attributes["providers"] == nil {
				g.deps[call] = append(g.deps[call], planBlock{dir, "@defaults"})
			}
			k = call
		}
		if b.Type == "resource" || b.Type == "data" || b.Type == "ephemeral" {
			g.defaultProvider(k, b)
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
				g.defaultProvider(k, c)
			}
		}
		g.body(k, b, nil)
	}
}

func (g *conditionGraph) defaultProvider(k planBlock, b *hclsyntax.Block) {
	if len(b.Labels) != 0 && b.Body.Attributes["provider"] == nil {
		name, _, _ := strings.Cut(b.Labels[0], "_")
		g.deps[k] = append(g.deps[k], planBlock{k.dir, "provider." + name})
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
		switch {
		case b.Type == "module" && name == "providers":
			// Keys name child providers. Only values bind caller configurations.
			if obj, ok := a.Expr.(*hclsyntax.ObjectConsExpr); ok {
				for _, item := range obj.Items {
					g.providerRef(k, item.ValueExpr)
				}
			} else {
				g.deps[k] = append(g.deps[k], planBlock{k.dir, ""})
			}
		case (b.Type == "resource" || b.Type == "data" || b.Type == "ephemeral") && name == "provider":
			g.providerRef(k, a.Expr)
		default:
			g.refs(k, a.Expr, active)
		}
	}
	for _, c := range b.Body.Blocks {
		g.body(k, c, inner)
	}
}

func (g *conditionGraph) providerRef(k planBlock, e hclsyntax.Expression) {
	name := ""
	if tr, diags := hcl.AbsTraversalForExpr(e); !diags.HasErrors() && len(tr) <= 2 {
		name = tr.RootName()
		if len(tr) == 2 {
			name += "." + attrName(tr[1])
		}
	} else if v, ok := facts.Constant(e); ok && v.Type() == cty.String && !v.IsNull() {
		name = v.AsString()
	}
	if name != "" {
		name = "provider." + name
	}
	g.deps[k] = append(g.deps[k], planBlock{k.dir, name})
}

func (g *conditionGraph) refs(k planBlock, e hclsyntax.Expression, scope []string) {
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
		}
	}
}

// Keep a limit only if it accounts for every path to the block.
func recordCause(causes map[planBlock]string, k planBlock, limit string) {
	if prev, ok := causes[k]; ok && prev != limit {
		limit = ""
	}
	causes[k] = limit
}

// Every ordinary module is a root, including any that changed. Follow
// its calls even through examples, tests and wrappers. Only a change
// inside those directories also needs the other changed roots.
func (g *conditionGraph) activeDirs(changes []change) map[string]bool {
	children := map[string][]string{}
	for call, child := range g.calls {
		if child != "" {
			children[call.dir] = append(children[call.dir], child)
		}
	}
	var todo []string
	for k := range g.deps {
		if k.addr == "" && !ignoredCaller(k.dir) {
			todo = append(todo, k.dir)
		}
	}
	for _, ch := range changes {
		todo = append(todo, path.Dir(ch.path))
		if ch.prev != "" {
			todo = append(todo, path.Dir(ch.prev))
		}
	}
	active := map[string]bool{}
	for len(todo) > 0 {
		dir := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !active[dir] {
			active[dir] = true
			todo = append(todo, children[dir]...)
		}
	}
	return active
}

func (g *conditionGraph) affected(other *conditionGraph, changes []change, affected map[planBlock]string) {
	active := g.activeDirs(changes)
	// Keep call edges local to this walk. The same tree may also be
	// checked with a different set of roots.
	links := map[planBlock][]planBlock{}
	roots := map[string][]planBlock{}
	for key := range g.conditions {
		if active[key.owner.dir] && other.conditions[key] {
			roots[""] = append(roots[""], key.owner)
		}
	}
	for call, child := range g.calls {
		if !active[call.dir] {
			continue
		}
		if _, ok := g.deps[planBlock{child, ""}]; child == "" || !ok {
			roots[""] = append(roots[""], call)
			continue
		}
		parents := planBlock{child, "@calls"}
		links[parents] = append(links[parents], call)
		ref := planBlock{call.dir, strings.TrimPrefix(call.addr, "@")}
		links[ref] = append(links[ref], planBlock{child, "@outputs"})
	}
	var opaque []string
	for k, limit := range g.opaque {
		if active[k.dir] {
			roots[limit] = append(roots[limit], k)
			opaque = append(opaque, limit)
		}
	}
	if len(opaque) != 0 {
		limit := oneLimit(opaque)
		for k := range g.deps {
			if k.addr == "@outputs" && active[k.dir] {
				roots[limit] = append(roots[limit], k)
			}
		}
	}
	for limit, todo := range roots {
		g.walk(todo, limit, links, affected)
	}
}

// At most three walks, one each for known conditions, file size and parser limits.
func (g *conditionGraph) walk(todo []planBlock, limit string, links map[planBlock][]planBlock, affected map[planBlock]string) {
	seen := map[planBlock]bool{}
	budget := len(g.calls) + len(g.deps)
	for len(todo) > 0 {
		k := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[k] {
			continue
		}
		seen[k] = true
		recordCause(affected, k, limit)
		deps, ok := g.deps[k]
		if !ok {
			switch {
			case strings.HasPrefix(k.addr, "provider."):
				// A caller can supply a missing provider. If the name is
				// configured here but the binding is unknown, fail closed.
				name, _, _ := strings.Cut(strings.TrimPrefix(k.addr, "provider."), ".")
				if g.providers[name] == nil {
					break
				}
				if g.providers[name][k.dir] {
					todo = append(todo, planBlock{k.dir, ""})
				}
				parents := links[planBlock{k.dir, "@calls"}]
				// Bound the product of distinct bindings and caller edges.
				// Refuse the whole walk on exhaustion, in any visit order.
				budget -= len(parents)
				if budget < 0 {
					for node := range g.deps {
						recordCause(affected, node, limit)
					}
					return
				}
				for _, call := range parents {
					todo = append(todo, planBlock{call.dir, k.addr})
				}
			case k.addr == "@outputs" || !strings.HasPrefix(k.addr, "@"):
				todo = append(todo, planBlock{k.dir, ""})
			}
		}
		todo = append(todo, deps...)
		todo = append(todo, links[k]...)
		todo = append(todo, planBlock{k.dir, "@calls"})
	}
}

func (c *classifier) checkConditions(specs []spec, changes []change) {
	// Group changes by the callers they must consider. A standalone
	// example edited in the same diff counts only for changes inside
	// examples, tests or wrappers.
	groups := map[bool][]int{}
	for i, s := range specs {
		if s.res != nil && s.reason == "" && !s.forEachOnly && slices.Contains(levelsOf[s.cat], LevelL4) {
			inside := ignoredCaller(path.Dir(s.file))
			groups[inside] = append(groups[inside], i)
		}
	}
	if len(groups) == 0 {
		return
	}
	b, h := c.sites.graphs[0], c.sites.graphs[1]
	b.finish(c.lim)
	h.finish(c.lim)
	for inside, indices := range groups {
		var extra []change
		if inside {
			extra = changes
		}
		affected := map[planBlock]string{}
		b.affected(h, extra, affected)
		h.affected(b, extra, affected)
		for _, i := range indices {
			s := &specs[i]
			if limit, ok := affected[planBlock{path.Dir(s.file), s.addr}]; ok {
				s.reason = reasonCondition
				s.limit = limit
			}
		}
	}
}
