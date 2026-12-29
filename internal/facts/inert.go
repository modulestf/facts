package facts

import (
	"cmp"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Anchors of a read site: what its path is relative to.
const (
	AnchorModule = "module" // the directory of the module that holds the site, path.module
	AnchorRoot   = "root"   // the root module of a run: the repository root or an example
	AnchorNone   = "none"   // unknown: the site may read any path
)

// docExts are the extensions of documentation files, at any depth.
var docExts = []string{".md", ".markdown", ".rst", ".adoc"}

// docNames are repository metadata files, at any depth.
var docNames = map[string]bool{
	"LICENSE": true, "LICENSE.txt": true, "NOTICE": true, "CODEOWNERS": true, ".gitignore": true,
	".gitattributes": true, ".editorconfig": true, ".pre-commit-config.yaml": true, ".releaserc.json": true,
	".releaserc": true, ".terraform-docs.yml": true, ".markdownlint.json": true, ".markdownlint.yaml": true,
}

// docDirs are top-level directories of documentation and repository
// metadata: everything under them is inert unless it is configuration.
var docDirs = []string{"docs/", ".github/"}

// InertDocPath reports whether p is an enumerated documentation or metadata
// path, which no plan reads unless an HCL read site reaches it; see
// ReadSites. Configuration, variable, test and lock files never are.
func InertDocPath(p string) bool {
	base := path.Base(p)
	for _, ext := range []string{".tf", ".tf.json", ".tofu", ".tofu.json", ".tfvars", ".tfvars.json", ".hcl"} {
		if strings.HasSuffix(base, ext) {
			return false
		}
	}
	if docNames[base] {
		return true
	}
	for _, ext := range docExts {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	for _, d := range docDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

// ReadSite is one place in the HCL of a tree that may read a file: the first
// argument of a file function, an attribute a resource, data source or
// provisioner reads a file or runs a program from, or any other string that
// is a path, anchored at path.module, path.root or path.cwd, or a plain
// literal other than an IAM path that goes only to IAM path arguments (see
// iamPathText). Text is the static part of the path after its anchor; Exact
// is set when the path has no dynamic part.
type ReadSite struct {
	File   string // tree path of the .tf file
	Line   int
	Kind   string // the function or attribute name, or "path" for any other string
	Anchor string // AnchorModule, AnchorRoot or AnchorNone
	Dir    string // the directory of the module that holds the site
	Text   string
	Exact  bool
	// climbs is set when a dynamic part follows the static text, so its value
	// may hold ".." and leave it; tail is the literal text the path ends in.
	climbs bool
	tail   string
	plain  bool // no read function or attribute, and no path.* anchor
}

// readFuncs are the functions whose first argument is a path they read.
var readFuncs = map[string]bool{
	"file": true, "filebase64": true, "filemd5": true, "filesha1": true, "filesha256": true, "filesha512": true,
	"filebase64sha256": true, "filebase64sha512": true, "fileexists": true, "fileset": true, "templatefile": true,
}

// How a read attribute names what it reads.
const (
	readsPath  = 1 // a path
	readsShell = 2 // a command line or program a shell or the OS runs: it may read any file
)

// readAttrs are, by resource or data source type, or by provisioner type, the
// attributes that name a file the plan or apply reads or a program it runs.
var readAttrs = map[string]map[string]int{
	"local_file":           {"filename": readsPath, "source": readsPath},
	"local_sensitive_file": {"filename": readsPath, "source": readsPath},
	"archive_file":         {"source_file": readsPath, "source_dir": readsPath},
	"external":             {"program": readsShell, "working_dir": readsPath},
	"local-exec":           {"command": readsShell, "working_dir": readsPath, "interpreter": readsShell},
	"remote-exec":          {"script": readsPath, "scripts": readsPath},
	"file":                 {"source": readsPath},
}

// defaultMaxReadSites bounds the read sites of one tree; a tree with more is
// treated as one that does not parse. Tests lower it through Limits.
const defaultMaxReadSites = 100000

func (l Limits) readSitesCap() int { return cmp.Or(l.maxReadSites, defaultMaxReadSites) }

// ReadSites lists the read sites of every *.tf file of t. complete is false
// when a file cannot be parsed, the tree holds a .tf.json, .tofu or
// .tofu.json file, or it has more than its cap of sites,
// so a path no site reaches may still be read. It stops with ErrDeadline
// when lim's deadline passes.
func ReadSites(t *Tree, lim Limits) (sites []ReadSite, complete bool, err error) {
	var held []heldSite
	refs := map[string]bool{}
	uses := flowUses{}
	overrides := map[string]bool{}
	for _, p := range t.Paths {
		if isOverride(path.Base(p)) {
			overrides[path.Dir(p)] = true
		}
	}
	for _, p := range t.Paths {
		if err := lim.expired(); err != nil {
			return nil, false, err
		}
		if !configPath(p) {
			continue
		}
		name := path.Base(p)
		e := t.Entries[p]
		if e.Kind != KindFile || !hclName(name) {
			return nil, false, nil // a JSON or OpenTofu file is not scanned; OpenTofu reads a .tofu file in place of its .tf file
		}
		body, _, err := parseBody(name, e.Data, lim)
		if err != nil {
			return nil, false, nil
		}
		s := siteScan{dir: path.Dir(p), file: p, refs: refs, uses: uses, overrides: overrides[path.Dir(p)]}
		s.body(body, "", "", "", false)
		held = append(held, s.held...)
		if sites = append(sites, s.sites...); len(sites) > lim.readSitesCap() {
			return nil, false, nil
		}
	}
	if sites, complete, err = keepHeld(t, sites, held, uses, refs, lim); !complete {
		return nil, false, err
	}
	roots := exampleRoots(t)
	if err := settleClimbs(t, sites, roots, lim); err != nil {
		return nil, false, err
	}
	sites, err = templateSites(t, sites, lim)
	if err != nil {
		return nil, false, err
	}
	links, err := linkSites(t, sites, roots, lim)
	if err != nil {
		return nil, false, err
	}
	sites = append(sites, links...)
	return sites, len(sites) <= lim.readSitesCap(), nil
}

// keepHeld adds to sites the sites of each held IAM path literal that may be
// read as a path: one whose value may go anywhere but the path or
// path_prefix of aws_iam_* blocks no expression reads (see iamRef).
// complete is false once sites pass the read-site cap. It stops with
// ErrDeadline when lim's deadline passes.
func keepHeld(t *Tree, sites []ReadSite, held []heldSite, uses flowUses, refs map[string]bool, lim Limits) (_ []ReadSite, complete bool, err error) {
	for _, h := range held {
		if err := lim.expired(); err != nil {
			return nil, false, err
		}
		steps := 0
		blocks, ok := uses.sinks(t, h.to, map[flowNode]bool{}, &steps)
		if !ok || slices.ContainsFunc(blocks, func(b string) bool { return refs[b] }) {
			if sites = append(sites, h.sites...); len(sites) > lim.readSitesCap() {
				return nil, false, nil
			}
		}
	}
	return sites, true, nil
}

// templateSites adds the read sites inside the templates templatefile reads:
// a file function called in a template reads a path relative to the root
// module, or any path when its argument is a template variable. A template
// that does not parse may read any file. Each site is the module's that
// calls templatefile. A templatefile site that reaches every file adds
// nothing.
func templateSites(t *Tree, sites []ReadSite, lim Limits) ([]ReadSite, error) {
	roots := exampleRoots(t)
	n := len(sites)
	for _, call := range sites[:n] {
		if call.Kind != "templatefile" || call.anyFile() {
			continue
		}
		for _, p := range t.Paths {
			if err := lim.expired(); err != nil {
				return nil, err
			}
			e := t.Entries[p]
			if !call.Reaches(p, roots) {
				continue
			}
			s := siteScan{dir: call.Dir, file: p}
			if e.Kind != KindFile || e.opaque {
				s.sites = append(s.sites, ReadSite{File: p, Line: 1, Kind: "template", Anchor: AnchorNone, Dir: call.Dir})
			} else if expr, err := parseTemplate(p, e.Data, lim); err != nil {
				s.sites = append(s.sites, ReadSite{File: p, Line: 1, Kind: "template", Anchor: AnchorNone, Dir: call.Dir})
			} else {
				s.funcs(expr)
			}
			if sites = append(sites, s.sites...); len(sites) > lim.readSitesCap() {
				return sites, nil
			}
		}
	}
	return sites, nil
}

// parseTemplate parses a template within the limits parseSyntax applies. A
// panic in the parser is recovered and reported as an error.
func parseTemplate(name string, src []byte, lim Limits) (expr hclsyntax.Expression, err error) {
	defer func() {
		if r := recover(); r != nil {
			expr, err = nil, errors.New("internal error while parsing")
		}
	}()
	tokens, diags := hclsyntax.LexTemplate(src, name, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, errors.New("parse error")
	}
	if len(tokens) > lim.MaxTokens || nestingDepth(tokens) > lim.MaxDepth || prefixRun(tokens) > lim.MaxPrefixOps {
		return nil, errors.New("over a parser limit")
	}
	if err := lim.chargeTokens(len(tokens)); err != nil {
		return nil, err
	}
	expr, diags = hclsyntax.ParseTemplate(src, name, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, errors.New("parse error")
	}
	return expr, nil
}

// exampleRoots lists "." and every first-level directory under examples/
// that holds a .tf file: the root modules a path from path.root or path.cwd
// may be relative to.
func exampleRoots(t *Tree) []string {
	roots := []string{"."}
	for d := range t.Dirs {
		if parts := strings.Split(d, "/"); len(parts) == 2 && parts[0] == "examples" && holdsTF(t, d) {
			roots = append(roots, d)
		}
	}
	slices.Sort(roots[1:])
	return roots
}

// holdsTF reports whether a directory holds a .tf entry directly.
func holdsTF(t *Tree, d string) bool {
	return slices.ContainsFunc(t.DirEntries(d), func(e *Entry) bool {
		name := path.Base(e.Path)
		return strings.HasSuffix(name, ".tf") && !ignoredName(name)
	})
}

// siteScan collects the read sites of one file.
type siteScan struct {
	dir, file string
	sites     []ReadSite
	held      []heldSite      // the sites of IAM path literals, kept only if they may be read as a path
	refs      map[string]bool // the aws_iam_* blocks some expression reads whole or by path; see iamRef
	uses      flowUses        // where each variable and local of the tree goes; see flowHolder
	overrides bool            // the directory holds an override file, which may change a module's source
}

// isOverride reports an override file name, whose blocks Terraform merges
// into the blocks of the same name in the other files of its directory.
func isOverride(name string) bool {
	return name == "override.tf" || strings.HasSuffix(name, "_override.tf")
}

// heldSite holds the read sites of one IAM path literal (see iamPathText)
// that is the whole value of an argument; to says where that value goes.
type heldSite struct {
	to    flowHolder
	sites []ReadSite
}

// flowNode is a variable or local of the module in dir; kind is "var" or
// "local".
type flowNode struct{ kind, dir, name string }

// flowHolder is what the whole value of an argument goes to: the path or
// path_prefix of the aws_iam_* block named block, the variable or local
// node, or, when opaque, anything, as when the value is joined, passed to a
// function or to a module whose code the tree does not hold. call marks a
// module argument: node is then the variable of the called module, which
// counts only when the tree holds that module's configuration.
type flowHolder struct {
	block  string
	node   flowNode
	call   bool
	opaque bool
}

// flowUses lists, for each variable and local, where its references go.
type flowUses map[flowNode][]flowHolder

// maxFlowSteps bounds the holders sinks visits for one literal; past it the
// literal stays a read site.
const maxFlowSteps = 256

// body scans a body; kind is the type of the block that holds it, label its
// first label, the resource or provisioner type, and name its second. top is
// set for the body of a block at the top level of a file.
func (s *siteScan) body(b *hclsyntax.Body, kind, label, name string, top bool) {
	for attr, a := range b.Attributes {
		if kind == "module" && (attr == "source" || attr == "version") {
			continue // a local source is an edge of the call graph, not a file read
		}
		if how := readAttrs[label][attr]; how != 0 && (kind == "resource" || kind == "data" || kind == "provisioner") {
			if how == readsShell {
				s.sites = append(s.sites, ReadSite{File: s.file, Line: a.Expr.Range().Start.Line, Kind: attr, Anchor: AnchorNone, Dir: s.dir})
			} else {
				s.add(attr, a.Expr, true)
			}
		}
		to := s.holder(b, kind, label, name, attr, top)
		s.flow(a.Expr, to)
		if !iamPathText(a.Expr) {
			s.expr(a.Expr)
			continue
		}
		h := siteScan{dir: s.dir, file: s.file, refs: map[string]bool{}}
		h.expr(a.Expr)
		s.held = append(s.held, heldSite{to: to, sites: h.sites})
	}
	for _, blk := range b.Blocks {
		label, name := "", ""
		if len(blk.Labels) > 0 {
			label = blk.Labels[0]
		}
		if len(blk.Labels) > 1 {
			name = blk.Labels[1]
		}
		s.body(blk.Body, blk.Type, label, name, kind == "")
	}
}

// holder returns where the whole value of argument attr of a block goes: the
// IAM path of an aws_iam_* resource or data block, a local, a variable's
// default, or the variable of a module whose source is a local path inside
// the tree. Anything else is opaque, an output value and a meta-argument
// included.
func (s *siteScan) holder(b *hclsyntax.Body, kind, label, name, attr string, top bool) flowHolder {
	switch {
	case !top:
	case (kind == "resource" || kind == "data") && strings.HasPrefix(label, "aws_iam_") && (attr == "path" || attr == "path_prefix"):
		block := label + "." + name
		if kind == "data" {
			block = "data." + block
		}
		return flowHolder{block: block}
	case kind == "locals":
		return flowHolder{node: flowNode{"local", s.dir, attr}}
	case kind == "variable" && attr == "default":
		return flowHolder{node: flowNode{"var", s.dir, label}}
	case kind == "module" && !moduleMeta[attr] && !s.overrides:
		if dir, ok := s.localSource(b); ok {
			return flowHolder{node: flowNode{"var", dir, attr}, call: true}
		}
	}
	return flowHolder{opaque: true}
}

// localSource returns the directory a module block's source names, when it
// is a literal local path. One outside the tree holds no configuration of it,
// which sinks checks.
func (s *siteScan) localSource(b *hclsyntax.Body) (string, bool) {
	a, ok := b.Attributes["source"]
	if !ok {
		return "", false
	}
	_, text, exact := staticPath(a.Expr)
	if !exact || !strings.HasPrefix(text, "./") && !strings.HasPrefix(text, "../") {
		return "", false
	}
	return path.Join(s.dir, text), true
}

// moduleMeta are the meta-arguments of a module block, which no variable of
// the called module receives.
var moduleMeta = map[string]bool{"count": true, "for_each": true, "providers": true, "depends_on": true}

// flow records in uses where each reference in e goes: to to when e is that
// reference alone, as in path = var.p, and anywhere when e does more with it.
// Only the uses of variables and locals are ever looked up; a step that is no
// attribute name, as in var["p"], keys no variable.
func (s *siteScan) flow(e hclsyntax.Expression, to flowHolder) {
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		x, ok := n.(*hclsyntax.ScopeTraversalExpr)
		if !ok || len(x.Traversal) < 2 {
			return nil
		}
		a, _ := x.Traversal[1].(hcl.TraverseAttr)
		h := to
		if hclsyntax.Expression(x) != e || len(x.Traversal) != 2 {
			h = flowHolder{opaque: true}
		}
		node := flowNode{x.Traversal.RootName(), s.dir, a.Name}
		s.uses[node] = append(s.uses[node], h)
		return nil
	})
}

// sinks returns the aws_iam_* blocks whose IAM path a value that goes to h
// ends in, and false when it may also go anywhere else: an opaque holder,
// a module the tree does not hold, or more than steps holders. A value that
// a variable or local nobody reads holds goes nowhere.
func (u flowUses) sinks(t *Tree, h flowHolder, seen map[flowNode]bool, steps *int) ([]string, bool) {
	if *steps++; *steps > maxFlowSteps || h.opaque || h.call && !holdsTF(t, h.node.dir) {
		return nil, false
	}
	if h.block != "" {
		return []string{h.block}, true
	}
	if seen[h.node] {
		return nil, true
	}
	seen[h.node] = true
	var blocks []string
	for _, next := range u[h.node] {
		b, ok := u.sinks(t, next, seen, steps)
		if !ok {
			return nil, false
		}
		blocks = append(blocks, b...)
	}
	return blocks, true
}

// iamPathText reports whether e is a plain string that is an IAM path: "/"
// alone, or text of printable ASCII between a leading and a trailing "/", as
// in "/service-role/". Such a literal is no read site when it goes only to
// the IAM path of aws_iam_* blocks no expression reads by path (see sinks
// and iamRef): joined to the root module, "/" would name the whole tree. Any
// other literal, and one that may also go anywhere else, a module argument
// whose module the tree does not hold, a join separator or a variable
// default joined to path.module included, stays a read site.
func iamPathText(e hclsyntax.Expression) bool {
	anchor, text, exact := staticPath(e)
	if anchor != AnchorRoot || !exact || len(text) > maxIAMPath || !strings.HasPrefix(text, "/") || !strings.HasSuffix(text, "/") {
		return false
	}
	return !strings.ContainsFunc(text, func(r rune) bool { return r < 0x21 || r > 0x7e })
}

// maxIAMPath is the length limit of an IAM path.
const maxIAMPath = 512

// iamRef returns the address of the aws_iam_* resource or data block that t
// names, as refs and flowHolder key it, and whether t reads the block whole
// or its path or path_prefix. Index and splat steps after the address stay
// on the block, so aws_iam_role.r["k"].path and resource.aws_iam_role.r.path
// read it; an attribute other than path or path_prefix does not. A reference the traversal does not finish, as in
// aws_iam_role.r[*].path or aws_iam_role.r[each.key].arn, names the block
// whole, so it counts.
func iamRef(t hcl.Traversal) (string, bool) {
	var names []string
	want := 2
	switch root := t.RootName(); root {
	case "resource": // resource.<type>.<name> is the address <type>.<name>
	case "data":
		names, want = []string{root}, 3
	default:
		names = []string{root}
	}
	steps := t[1:]
	for len(names) < want {
		if len(steps) == 0 {
			return "", false
		}
		a, ok := steps[0].(hcl.TraverseAttr)
		if !ok {
			return "", false
		}
		names, steps = append(names, a.Name), steps[1:]
	}
	if !strings.HasPrefix(names[want-2], "aws_iam_") {
		return "", false
	}
	for _, st := range steps {
		if a, ok := st.(hcl.TraverseAttr); ok {
			return strings.Join(names, "."), a.Name == "path" || a.Name == "path_prefix"
		}
	}
	return strings.Join(names, "."), true
}

// funcs adds the read function calls inside e, a template.
func (s *siteScan) funcs(e hclsyntax.Expression) {
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		if x, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			s.call(x)
		}
		return nil
	})
}

// expr adds the read function calls and the path strings inside e, and
// records in refs the aws_iam_* blocks it reads.
func (s *siteScan) expr(e hclsyntax.Expression) {
	parts := map[hclsyntax.Node]bool{}                                 // literal parts of a template, judged with it
	gone := map[hclsyntax.Node]bool{}                                  // arguments whose text the call's result never holds
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics { // the walker returns no diagnostics
		switch x := n.(type) {
		case *hclsyntax.ScopeTraversalExpr:
			if block, ok := iamRef(x.Traversal); ok {
				s.refs[block] = true
			}
		case *hclsyntax.FunctionCallExpr:
			s.call(x)
			if i, ok := goneArg[strings.TrimPrefix(x.Name, "core::")]; ok && i < len(x.Args) {
				gone[x.Args[i]] = true
			}
		case *hclsyntax.TemplateExpr:
			for _, p := range x.Parts {
				parts[p] = true
			}
			if !gone[x] {
				s.add("path", x, false)
			}
		case *hclsyntax.TemplateWrapExpr:
			if !gone[x] {
				s.add("path", x, false)
			}
		case *hclsyntax.LiteralValueExpr:
			if !parts[x] {
				s.add("path", x, false)
			}
		}
		return nil
	})
}

// call adds what a function call reads: the path of a function in readFuncs,
// by its plain name or in the core:: namespace, or any file for a call that
// may read one the scan cannot name, which is a provider's function, a
// template given as a string, and a path or pattern it does not read as plain
// text.
func (s *siteScan) call(x *hclsyntax.FunctionCallExpr) {
	name := strings.TrimPrefix(x.Name, "core::")
	switch {
	case strings.Contains(name, "::"), name == "templatestring", readFuncs[name] && !plainPaths(name, x.Args):
		s.sites = append(s.sites, ReadSite{File: s.file, Line: x.NameRange.Start.Line, Kind: name, Anchor: AnchorNone, Dir: s.dir})
	case readFuncs[name]:
		s.add(name, x.Args[0], true)
	}
}

// plainPaths reports the arguments of a read function whose text the scan can
// compare with the paths of the tree: printable ASCII with no backslash, and
// for fileset no wildcard in the directory and a literal pattern that does not
// leave it.
func plainPaths(name string, args []hclsyntax.Expression) bool {
	if len(args) == 0 {
		return false
	}
	text := func(e hclsyntax.Expression) (string, bool) {
		all, literal := "", true
		for i, p := range pathParts(e) {
			all += p.text
			literal = literal && (p.literal || i == 0 && p.anchor != "")
		}
		return all, literal
	}
	dir, _ := text(args[0])
	if strings.ContainsFunc(dir, func(r rune) bool { return r < 0x20 || r > 0x7e || r == '\\' }) {
		return false
	}
	if name != "fileset" {
		return true
	}
	if len(args) != 2 || strings.ContainsAny(dir, "*?[{") {
		return false
	}
	pattern, literal := text(args[1])
	return literal && !strings.Contains(pattern, "..")
}

// goneArg is, by built-in function, the index of the argument whose text
// the result never holds: what replace replaces, the separator split splits
// on, the characters or affix a trim removes, and what startswith, endswith
// and strcontains look for. A string there is no path, as the "/" of
// replace(var.name, "/", "-"); the other arguments stay judged, and a read
// function inside any argument stays a read site.
var goneArg = map[string]int{
	"replace": 1, "split": 0, "trim": 1, "trimprefix": 1, "trimsuffix": 1,
	"startswith": 1, "endswith": 1, "strcontains": 1,
}

// add records e as a read site. A read site, from a read function or
// attribute, whose path has no known anchor may read anything; any other
// string counts only when it is anchored or a non-empty literal.
func (s *siteScan) add(kind string, e hclsyntax.Expression, read bool) {
	anchor, text, exact := staticPath(e)
	switch {
	case anchor == AnchorNone && !read:
		return
	case !read && anchor == AnchorRoot && exact && path.Clean(text) == ".":
		return // an empty or "." string, as in a default of "", reads nothing by itself
	}
	climbs, tail, anchored := dynamicTail(e)
	s.sites = append(s.sites, ReadSite{File: s.file, Line: e.Range().Start.Line, Kind: kind, Anchor: anchor,
		Dir: s.dir, Text: text, Exact: exact, climbs: climbs, tail: tail, plain: !read && !anchored})
}

// dynamicTail reports whether the path e is has a dynamic part after its
// anchor, the literal text after the last one, and whether it starts with
// path.module, path.root or path.cwd.
func dynamicTail(e hclsyntax.Expression) (dynamic bool, tail string, anchored bool) {
	for i, p := range pathParts(e) {
		switch {
		case i == 0 && p.anchor != "":
			anchored = true
		case p.literal:
			tail += p.text
		default:
			dynamic, tail = true, ""
		}
	}
	return dynamic, tail, anchored
}

// tailName is the lower case text the last name of a climbing path ends in,
// or "" when that text rules no file out: it has no extension, so the path
// may be any directory, or it holds a wildcard or a "..".
func (s ReadSite) tailName() string {
	name := strings.ToLower(s.tail[strings.LastIndex(s.tail, "/")+1:])
	if strings.ContainsAny(name, `*?[{\`) || strings.Trim(path.Ext(name), ".") == "" {
		return ""
	}
	return name
}

// anyFile reports a site that may read every file.
func (s ReadSite) anyFile() bool { return s.Anchor == AnchorNone || s.climbs && s.tailName() == "" }

// climbsTo reports whether the dynamic part of the site may lead to p: p, or
// a directory that holds it, ends in the site's literal tail.
func (s ReadSite) climbsTo(p string) bool {
	if !s.climbs {
		return false
	}
	name := s.tailName()
	for q := strings.ToLower(p); q != "."; q = path.Dir(q) {
		if strings.HasSuffix(q, name) {
			return true
		}
	}
	return false
}

// settleClimbs clears climbs on a plain string, such as an ARN, whose static
// text starts no directory of the tree: a path that climbs must first enter
// one.
func settleClimbs(t *Tree, sites []ReadSite, roots []string, lim Limits) error {
	for i := range sites {
		if err := lim.expired(); err != nil {
			return err
		}
		if s := &sites[i]; s.climbs && s.plain {
			s.climbs = slices.ContainsFunc(roots, func(r string) bool {
				full := strings.ToLower(path.Join(r, s.Text))
				for d := range t.Dirs {
					if d != "." && strings.HasPrefix(strings.ToLower(d), full) {
						return true
					}
				}
				return false
			})
		}
	}
	return nil
}

// linkSites returns a site that may read any file for each symbolic link a
// site may read, or read through: the link stands for another file.
func linkSites(t *Tree, sites []ReadSite, roots []string, lim Limits) ([]ReadSite, error) {
	var out []ReadSite
	for _, p := range t.Paths {
		if t.Entries[p].Kind != KindSymlink {
			continue
		}
		if err := lim.expired(); err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(sites, func(s ReadSite) bool { return s.ReachesDir(p, roots) }); i >= 0 {
			s := sites[i]
			out = append(out, ReadSite{File: s.File, Line: s.Line, Kind: "link", Anchor: AnchorNone, Dir: s.Dir})
		}
	}
	return out, nil
}

// staticPath returns the anchor of the path e is, the static text after it
// up to its first dynamic part, and whether there is no dynamic part.
func staticPath(e hclsyntax.Expression) (anchor, text string, exact bool) {
	parts := pathParts(e)
	anchor = AnchorRoot
	for i, p := range parts {
		switch {
		case i == 0 && p.anchor != "":
			if anchor = p.anchor; len(parts) == 1 {
				return anchor, "", false // a directory: whatever is under it
			}
		case p.literal:
			text += p.text
		case i == 0:
			return AnchorNone, "", false
		default:
			return anchor, text, false
		}
	}
	return anchor, text, true
}

// pathPart is one part of a string: literal text, a path.module, path.root or
// path.cwd reference, or anything else, which is dynamic.
type pathPart struct {
	literal bool
	text    string
	anchor  string
}

// pathParts splits a string expression into its parts, through templates in
// templates and parentheses, so every reader of a path sees the same ones.
func pathParts(e hclsyntax.Expression) []pathPart {
	switch x := e.(type) {
	case *hclsyntax.TemplateWrapExpr:
		return pathParts(x.Wrapped)
	case *hclsyntax.ParenthesesExpr:
		return pathParts(x.Expression)
	case *hclsyntax.TemplateExpr:
		var out []pathPart
		for _, p := range x.Parts {
			out = append(out, pathParts(p)...)
		}
		return out
	case *hclsyntax.LiteralValueExpr:
		if x.Val.Type() == cty.String && x.Val.IsKnown() && !x.Val.IsNull() {
			return []pathPart{{literal: true, text: x.Val.AsString()}}
		}
	case *hclsyntax.ScopeTraversalExpr:
		return []pathPart{{anchor: pathAnchor(x)}}
	}
	return []pathPart{{}}
}

// pathAnchor returns the anchor of path.module, path.root or path.cwd, or "".
func pathAnchor(x *hclsyntax.ScopeTraversalExpr) string {
	if len(x.Traversal) != 2 || x.Traversal.RootName() != "path" {
		return ""
	}
	attr, ok := x.Traversal[1].(hcl.TraverseAttr)
	if !ok {
		return ""
	}
	switch attr.Name {
	case "module":
		return AnchorModule
	case "root", "cwd":
		return AnchorRoot
	}
	return ""
}

// Reaches reports whether the site may read p. roots are the directories a
// root-anchored path may be relative to. Letter case does not count: a disk may
// ignore it.
func (s ReadSite) Reaches(p string, roots []string) bool {
	p = strings.ToLower(p)
	bases := roots
	if s.climbsTo(p) {
		return true
	}
	switch s.Anchor {
	case AnchorNone:
		return true
	case AnchorModule:
		bases = []string{s.Dir}
	}
	for _, base := range bases {
		full := strings.ToLower(path.Join(base, s.Text))
		switch {
		case full == ".." || strings.HasPrefix(full, "../"):
			return true // it leaves the tree and may come back in by any path
		case full == "." || p == full || strings.HasPrefix(p, full+"/"):
			return true
		case !s.Exact && strings.HasPrefix(p, full):
			return true // a dynamic part may finish the name
		}
	}
	return false
}

// ReachesDir reports whether the site may read p or any path below it, for a
// p that stands for a directory whose files the tree does not hold, such as a
// gitlink.
func (s ReadSite) ReachesDir(p string, roots []string) bool {
	bases := roots
	if s.Anchor == AnchorModule {
		bases = []string{s.Dir}
	}
	for _, base := range bases {
		if strings.HasPrefix(strings.ToLower(path.Join(base, s.Text)), strings.ToLower(p)+"/") {
			return true
		}
	}
	return s.Reaches(p, roots)
}

// ReachedBy reports whether any of sites may read p.
func ReachedBy(p string, sites []ReadSite, roots []string) bool {
	for _, s := range sites {
		if s.Reaches(p, roots) {
			return true
		}
	}
	return false
}
