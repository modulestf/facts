package behaviour

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"

	"github.com/modulestf/facts/internal/facts"
	"github.com/modulestf/facts/internal/hclnorm"
	"github.com/modulestf/facts/internal/schema"
)

// Options are the inputs of Run. Exactly one of Base and Diff is set.
type Options struct {
	Head string
	Base string // a base tree
	Diff string // a diff file the base tree is rebuilt from
	// RepositoryRoot asserts that Head and Base are full repository snapshots.
	// Without both snapshots, caller-only version floors are not marked.
	RepositoryRoot bool
	// Schema is a `terraform providers schema -json` file. Without it every
	// changed resource argument may be Optional+Computed.
	Schema string
	Limits facts.Limits
}

// classifier holds the inputs of one run.
type classifier struct {
	head, base          *facts.Tree
	schema              *schema.Set
	lim                 facts.Limits
	views               map[string][2]*view // dir -> base and head view
	sites               *scan
	unreadable          bool            // no tree reads a file or holds a link
	outputs             map[string]bool // file -> addedOutputCovered
	renamed             map[string]bool // head path of a renamed entry
	repositorySnapshots bool            // both inputs are full repository trees
}

// change is one changed tree entry.
type change struct {
	path, prev string
	kind       string
	h, b       *facts.Entry // nil at the revision without the entry
}

// Run classifies the change from the base to the head tree.
func Run(o Options) (*Report, error) {
	if (o.Base == "") == (o.Diff == "") {
		return nil, errors.New("give exactly one of a base tree and a diff")
	}
	o.Limits.Stats.Phase("read_head")
	head, err := facts.ReadTree(o.Head, o.Limits)
	if err != nil {
		return nil, fmt.Errorf("head: %w", err)
	}
	o.Limits.Stats.Phase("read_base")
	var base *facts.Tree
	if o.Base != "" {
		if base, err = facts.ReadTree(o.Base, o.Limits); err != nil {
			return nil, fmt.Errorf("base: %w", err)
		}
	} else if base, _, err = facts.ReadDiffBase(head, o.Diff, o.Limits); err != nil {
		return nil, err
	}
	c := &classifier{
		head: head, base: base, lim: o.Limits,
		views: map[string][2]*view{}, outputs: map[string]bool{}, renamed: map[string]bool{},
		repositorySnapshots: o.RepositoryRoot && o.Base != "",
	}
	if o.Schema != "" {
		o.Limits.Stats.Phase("schema")
		if c.schema, err = schema.Load("", []string{o.Schema}, o.Limits.Deadline); err != nil {
			return nil, err
		}
	}
	o.Limits.Stats.Phase("classify")
	return c.run()
}

func (c *classifier) run() (*Report, error) {
	changes := diffEntries(c.head, c.base)
	sc, err := scanReadSites([]*facts.Tree{c.base, c.head}, c.lim)
	if err != nil {
		return nil, err
	}
	c.sites, c.unreadable = sc, sc.readsNoFile() && !hasLinks(c.base, c.head) && !namesFileRead(c.base, c.head)
	for _, ch := range changes {
		c.renamed[ch.path] = ch.prev != ""
	}
	var specs []spec
	inert := map[string]bool{}
	tfDirs := map[string]bool{}
	for _, ch := range changes {
		switch {
		case c.head.IsGitlink(ch.path) || c.base.IsGitlink(ch.path):
			specs = append(specs, spec{file: ch.path, cat: CatUnclassified, kind: ch.kind,
				reason: "a submodule commit pointer: the trees hold no content for it"})
		case ch.kind == KindMode:
			specs = append(specs, spec{file: ch.path, cat: CatUnclassified, kind: KindMode,
				reason: "a mode-only change; the content is the same"})
		case isConfigName(ch.path) || ch.prev != "" && isConfigName(ch.prev):
			tfDirs[path.Dir(ch.path)] = true
			if ch.prev != "" {
				tfDirs[path.Dir(ch.prev)] = true
			}
		case strings.HasSuffix(ch.path, ".tf.json"):
			specs = append(specs, spec{file: ch.path, cat: CatUnclassified, kind: ch.kind,
				reason: "a JSON configuration file is not decomposed"})
		case strings.HasSuffix(ch.path, ".tofu") || strings.HasSuffix(ch.path, ".tofu.json"):
			specs = append(specs, spec{file: ch.path, cat: CatUnclassified, kind: ch.kind,
				reason: "an OpenTofu configuration file is not decomposed"})
		default:
			if s, ok := c.fileChange(ch, sc); ok {
				specs = append(specs, s)
			} else {
				inert[ch.path] = true
			}
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(tfDirs)) {
		if c.newExample(dir, changes) {
			specs = append(specs, newExampleSpecs(dir, changes)...)
			continue
		}
		specs = append(specs, c.decompose(dir, changes)...)
	}
	c.checkConditions(specs, changes)
	specs = append(specs, readTF(changes, specs, sc)...)
	c.follow(specs)
	r := c.report(changes, specs, inert)
	if err := c.markExampleFloors(r.Triggers); err != nil {
		return nil, err
	}
	return r, nil
}

// fileChange returns the trigger of a changed file that is not a .tf file,
// or false when the entry is inert.
func (c *classifier) fileChange(ch change, sc *scan) (spec, bool) {
	s := spec{file: ch.path, cat: CatNonHCL, kind: ch.kind}
	docKind := func(e *facts.Entry) bool {
		return e == nil || e.Kind != facts.KindSymlink && e.Kind != facts.KindSpecial
	}
	inertPath := func(p string) bool { return facts.InertDocPath(p) || nativeTest(p) }
	switch {
	case path.Base(ch.path) == ".terraform.lock.hcl":
		s.reason = "the dependency lock file pins provider versions"
	case !inertPath(ch.path) || ch.prev != "" && !inertPath(ch.prev):
	case !docKind(ch.h) || !docKind(ch.b):
		s.reason = "a documentation or test path that is not a regular file"
	case !sc.complete:
		s.reason = "the read-site scan is incomplete: a .tf file does not parse, a configuration file is JSON or OpenTofu, or the tree has too many read sites"
	default:
		site, reached := sc.reachedBy(ch.path)
		if !reached && ch.prev != "" {
			site, reached = sc.reachedBy(ch.prev)
		}
		if !reached {
			s.reason = "the tree reads files or holds a link, so something may read the test file"
			return s, (nativeTest(ch.path) || nativeTest(ch.prev)) && !c.unreadable
		}
		s.reason = fmt.Sprintf("read by %s:%d", site.File, site.Line)
	}
	return s, true
}

// hasLinks reports a symbolic link in either tree: a read of it by its own
// path may be a read of any file.
func hasLinks(trees ...*facts.Tree) bool {
	return slices.ContainsFunc(trees, func(t *facts.Tree) bool {
		return slices.ContainsFunc(t.Paths, func(p string) bool { return t.Entries[p].Kind == facts.KindSymlink })
	})
}

// fileRead is a call of a built-in function that reads files, in any
// namespace, or a directory of the configuration, which a caller may hand
// whole to something that reads it.
var fileRead = regexp.MustCompile(`file[a-z0-9]*\s*[(/#]|path\s*\.\s*(?:module|root|cwd)`)

// exampleName is how the examples of a module family name themselves: the
// last segment of the directory, which reads nothing.
var exampleName = []byte("basename(path.cwd)")

// namesFileRead reports a configuration file in either tree whose text, a
// comment included, holds a fileRead, or one whose content is not read.
func namesFileRead(trees ...*facts.Tree) bool {
	return slices.ContainsFunc(trees, func(t *facts.Tree) bool {
		return slices.ContainsFunc(t.Paths, func(p string) bool {
			if !configLike(path.Base(p)) {
				return false
			}
			data := t.Entries[p].Data
			return data == nil || fileRead.Match(bytes.ReplaceAll(data, exampleName, nil))
		})
	})
}

// addedOutputCovered reports that the plan of its own example is the evidence
// for an output the change adds to file: nothing else calls the example, no
// tree reads a file, and no string names the file, which is not renamed.
func (c *classifier) addedOutputCovered(file string) bool {
	covered, done := c.outputs[file]
	dir := path.Dir(file)
	nested := func(p string) bool { return strings.HasPrefix(path.Dir(p), dir+"/") && configLike(path.Base(p)) }
	if !done {
		_, named := c.sites.reachedBy(file)
		covered = c.unreadable && !named && !c.renamed[file] && c.sealedExample(dir) &&
			!slices.ContainsFunc(c.base.Paths, nested) && !slices.ContainsFunc(c.head.Paths, nested)
		c.outputs[file] = covered
	}
	return covered
}

// nativeTest reports a native test file in a tests directory. Only
// terraform test reads it, so it changes nothing for a caller of the module.
func nativeTest(p string) bool {
	return path.Base(path.Dir(p)) == "tests" && strings.HasSuffix(p, ".tftest.hcl")
}

// readTF returns a trigger for each changed .tf file whose bytes a read site
// may read, or every one of them when the read-site scan is incomplete: its
// comments and layout are then data. The file's other triggers decide what
// its expressions evaluate to and say nothing of its bytes, so a file with
// one still gets a trigger when a site takes its bytes (see takesBytes),
// unless one that is never verified, for the whole file or with no level,
// stands in for it.
func readTF(changes []change, specs []spec, sc *scan) []spec {
	has, changed := map[string]bool{}, map[string]bool{}
	for _, s := range specs {
		changed[s.file] = true
		if s.noLevels || s.cat == CatUnclassified && s.addr == "" {
			has[s.file] = true
		}
	}
	var out []spec
	for _, ch := range changes {
		if ch.kind == KindMode || !isConfigName(ch.path) || has[ch.path] || ch.prev != "" && has[ch.prev] {
			continue
		}
		s := spec{file: ch.path, cat: CatNonHCL, kind: ch.kind}
		if !sc.complete {
			s.reason = "the read-site scan is incomplete, so the file's bytes may be read as data"
		} else {
			reads := sc.reachedBy
			if changed[ch.path] || ch.prev != "" && changed[ch.prev] {
				reads = func(p string) (facts.ReadSite, bool) { return sc.takesBytes(p, ch.kind == KindModified) }
			}
			site, ok := reads(ch.path)
			if !ok && ch.prev != "" {
				site, ok = reads(ch.prev)
			}
			if ok {
				s.reason = fmt.Sprintf("read by %s:%d", site.File, site.Line)
			}
		}
		if s.reason != "" {
			out = append(out, s)
		}
	}
	return out
}

// isConfigName reports a .tf file Terraform loads.
func isConfigName(p string) bool {
	name := path.Base(p)
	return strings.HasSuffix(name, ".tf") && !ignoredName(name)
}

// decompose returns the triggers of one module directory, or one trigger
// per changed .tf file of it when it cannot be decomposed.
func (c *classifier) decompose(dir string, changes []change) []spec {
	bv, bwhy, blim := buildView(c.base, dir, c.lim)
	hv, hwhy, hlim := buildView(c.head, dir, c.lim)
	if why := cmp.Or(hwhy, bwhy); why != "" {
		// A token only when each revision that refused did so for the
		// same review tool limit alone.
		var limits []string
		if bwhy != "" {
			limits = append(limits, blim)
		}
		if hwhy != "" {
			limits = append(limits, hlim)
		}
		limit := oneLimit(limits)
		var out []spec
		for _, ch := range changes {
			if ch.kind != KindMode && isConfigName(ch.path) && (path.Dir(ch.path) == dir || ch.prev != "" && path.Dir(ch.prev) == dir) {
				out = append(out, spec{file: ch.path, cat: CatUnclassified, kind: ch.kind, reason: why, limit: limit})
			}
		}
		return out
	}
	c.views[dir] = [2]*view{bv, hv}
	d := &decomposer{c: c, base: bv, head: hv}
	d.compare()
	return d.out
}

// A provider argument has one destination type at both revisions or none
// we can rely on. Terraform consumes dynamic for_each directly, without
// converting tuple elements or object values to a common type.
type argumentShape struct {
	typ    cty.Type
	direct bool
}

func (c *classifier) argumentShape(ctx *resourceCtx, p []string) argumentShape {
	if ctx.requirementChanged {
		return argumentShape{}
	}
	_, f := c.schema.Lookup(schema.Query{Source: ctx.source, DataSource: ctx.mode == itemData, Type: ctx.typ, Path: p})
	ty := argumentType(f.Attribute)
	if ty == cty.NilType || ty.HasDynamicTypes() {
		return argumentShape{}
	}
	return argumentShape{typ: ty}
}

// argumentType includes nested attributes, where even one dynamic field
// can make a list element's type depend on its siblings.
func argumentType(a *tfjson.SchemaAttribute) cty.Type {
	if a == nil {
		return cty.NilType
	}
	n := a.AttributeNestedType
	if n == nil {
		return a.AttributeType
	}
	fields := make(map[string]cty.Type, len(n.Attributes))
	for name, child := range n.Attributes {
		ty := argumentType(child)
		if ty == cty.NilType {
			return cty.NilType
		}
		fields[name] = ty
	}
	obj := cty.Object(fields)
	switch n.NestingMode {
	case tfjson.SchemaNestingModeSingle:
		return obj
	case tfjson.SchemaNestingModeList:
		return cty.List(obj)
	case tfjson.SchemaNestingModeMap:
		return cty.Map(obj)
	case tfjson.SchemaNestingModeSet:
		return cty.Set(obj)
	}
	return cty.NilType
}

// optionalComputed reports whether a changed resource argument may be
// Optional+Computed, and why. Anything short of a schema that has the
// attribute and says it is not both fails closed to yes.
func (c *classifier) optionalComputed(ctx *resourceCtx, attrPath []string) (bool, string) {
	name := strings.Join(attrPath, ".")
	if c.schema == nil {
		return true, "no provider schema was given, so " + name + " may be Optional and Computed"
	}
	source := ctx.source
	o, f := c.schema.Lookup(schema.Query{Source: source, DataSource: ctx.mode == itemData, Type: ctx.typ, Path: attrPath})
	switch {
	case o == schema.Unavailable:
		return true, "provider " + source + " is not in the schema file, so " + name + " may be Optional and Computed"
	case o == schema.AbsentFromSchema || f.Attribute == nil:
		return true, ctx.typ + "." + name + " is not an attribute in the schema file, so it may be Optional and Computed"
	case f.Attribute.Optional && f.Attribute.Computed:
		return true, "the provider schema marks " + name + " Optional and Computed"
	}
	return false, ""
}

// absentIsNull reports whether an argument at one revision only reads as
// null at the other: the given schema, at each revision's provider source,
// marks the path a plain attribute that is not write-only, reached through
// nested attribute types only. No schema, a changed provider requirement, a
// name absent at either source, a legacy nested block on the path or a
// disagreement is no.
func (c *classifier) absentIsNull(ctx *resourceCtx, attrPath []string) bool {
	if ctx == nil || ctx.requirementChanged || len(attrPath) == 0 {
		return false
	}
	for _, source := range []string{ctx.baseSource, ctx.source} {
		if !c.plainAttribute(source, ctx, attrPath) {
			return false
		}
	}
	return true
}

func (c *classifier) plainAttribute(source string, ctx *resourceCtx, attrPath []string) bool {
	q := schema.Query{Source: source, DataSource: ctx.mode == itemData, Type: ctx.typ}
	var f schema.Field
	for i := range attrPath {
		q.Path = attrPath[:i+1]
		var o schema.Outcome
		// Each prefix an attribute: walk passes one only through a nested
		// attribute type, and a legacy nested block is no attribute.
		if o, f = c.schema.Lookup(q); o != schema.Present || f.Attribute == nil {
			return false
		}
	}
	return !f.Attribute.WriteOnly
}

// diffEntries lists the changed entries, sorted by path. A removed and an
// added regular file with the same content are a rename.
func diffEntries(head, base *facts.Tree) []change {
	var out, added, gone []change
	for _, p := range head.Paths {
		h, b := head.Entries[p], base.Entries[p]
		switch {
		case b == nil:
			added = append(added, change{path: p, kind: KindAdded, h: h})
		case h.Kind == facts.KindFile && b.Kind == facts.KindFile && h.SHA256 == b.SHA256:
			if h.Executable() != b.Executable() {
				out = append(out, change{path: p, kind: KindMode, h: h, b: b})
			}
		case !h.Same(b):
			out = append(out, change{path: p, kind: KindModified, h: h, b: b})
		}
	}
	for _, p := range base.Paths {
		if head.Entries[p] == nil {
			gone = append(gone, change{path: p, kind: KindRemoved, b: base.Entries[p]})
		}
	}
	for _, a := range added {
		i := slices.IndexFunc(gone, func(g change) bool {
			return a.h.Kind == facts.KindFile && g.b.Kind == facts.KindFile && a.h.SHA256 == g.b.SHA256
		})
		if i < 0 {
			out = append(out, a)
			continue
		}
		out = append(out, change{path: a.path, prev: gone[i].path, kind: KindRenamed, h: a.h, b: gone[i].b})
		gone = slices.Delete(gone, i, i+1)
	}
	out = append(out, gone...)
	// A gitlink holds no content to compare: it is a modified entry whatever
	// was at its path before.
	for _, g := range facts.ChangedGitlinks(head, base) {
		out = slices.DeleteFunc(out, func(c change) bool { return c.path == g })
		out = append(out, change{path: g, kind: KindModified})
	}
	slices.SortFunc(out, func(x, y change) int { return strings.Compare(x.path, y.path) })
	return out
}

// report builds the report: triggers sorted and numbered, at most
// MaxTriggers that may need evidence and MaxOffLadderTriggers that no
// ladder level can verify,
// and each entry with the triggers in it.
func (c *classifier) report(changes []change, specs []spec, inertFiles map[string]bool) *Report {
	triggers := make([]Trigger, 0, len(specs))
	for _, s := range specs {
		triggers = append(triggers, c.trigger(s))
	}
	slices.SortStableFunc(triggers, compareTriggers)
	triggers = compactTriggers(triggers)
	triggers = mergeSameExpr(triggers)
	r := &Report{SchemaVersion: SchemaVersion, Inert: true, Entries: []Entry{}, Triggers: []Trigger{}}
	hasTrigger := map[string]bool{}
	for _, t := range triggers {
		hasTrigger[t.File] = true
	}
	triggers, r.Capped = capTriggers(triggers)
	ids := map[string][]string{}
	for i := range triggers {
		triggers[i].ID = fmt.Sprintf("T-%03d", i+1)
		ids[triggers[i].File] = append(ids[triggers[i].File], triggers[i].ID)
	}
	resolveFollows(triggers)
	r.Triggers = triggers
	for _, ch := range changes {
		e := Entry{Path: ch.path, ChangeKind: ch.kind, TriggerIDs: append([]string{}, ids[ch.path]...)}
		if ch.prev != "" {
			prev := ch.prev
			e.PreviousPath = &prev
			e.TriggerIDs = append(e.TriggerIDs, ids[ch.prev]...)
			slices.Sort(e.TriggerIDs)
		}
		// A .tf entry is inert when the decomposition attributes no change
		// to it, such as a comment or a block moved to another file.
		e.Inert = inertFiles[ch.path] || isConfigName(ch.path) && ch.kind != KindMode &&
			!hasTrigger[ch.path] && (ch.prev == "" || !hasTrigger[ch.prev]) && c.decomposed(ch)
		r.Inert = r.Inert && e.Inert
		r.Entries = append(r.Entries, e)
	}
	return r
}

// capTriggers keeps, in order, the first MaxTriggers triggers that may need
// evidence and the first MaxOffLadderTriggers that no ladder level can
// verify, so version
// floors that sort first never push a change past the cap. It returns the
// kept triggers and the count of the rest.
func capTriggers(ts []Trigger) ([]Trigger, int) {
	kept := make([]Trigger, 0, min(len(ts), MaxTriggers+MaxOffLadderTriggers))
	var evidence, off int
	for _, t := range ts {
		n, limit := &evidence, MaxTriggers
		if offLadder(t) {
			n, limit = &off, MaxOffLadderTriggers
		}
		if *n < limit {
			*n++
			kept = append(kept, t)
		}
	}
	return kept, len(ts) - len(kept)
}

// offLadder reports a trigger that no ladder level can verify: a version
// floor that selects compat alone, or a moved or renamed address, which
// selects no level, neither merged with another category nor following
// another trigger. Such a trigger stays unverifiable to claims-eval, as
// before; only the cap it counts toward differs.
func offLadder(t Trigger) bool {
	if len(t.AlsoCategories) > 0 || t.followSIDs != nil {
		return false
	}
	switch t.Category {
	case CatVersionFloor:
		return slices.Equal(t.Levels, []string{LevelCompat})
	case CatMoved:
		return len(t.Levels) == 0
	}
	return false
}

// decomposed reports whether the directories of a .tf change were
// decomposed, so a change with no trigger there truly has none.
func (c *classifier) decomposed(ch change) bool {
	if _, ok := c.views[path.Dir(ch.path)]; !ok {
		return false
	}
	if ch.prev != "" {
		_, ok := c.views[path.Dir(ch.prev)]
		return ok
	}
	return true
}

// trigger turns a spec into a trigger without its id.
func (c *classifier) trigger(s spec) Trigger {
	t := Trigger{File: s.file, Category: s.cat, ChangeKind: s.kind, ReferencedInputs: []Input{}, ContextualRefs: []string{},
		ForEachOnly: s.forEachOnly, BaseAbsent: s.baseAbsent, HeadAbsent: s.headAbsent,
		sids: []int{s.sid}, followSIDs: s.follows}
	if s.line > 0 {
		line := s.line
		t.Line = &line
	}
	if s.addr != "" {
		addr := s.addr
		t.Address = &addr
	}
	if s.attr != "" {
		attr := s.attr
		t.Attribute = &attr
	}
	reason := s.reason
	t.Limit = s.limit
	v := c.views[path.Dir(s.file)]
	// The L1 sweep evaluates the expression by itself, so its locals are put
	// in place. Every level gets the same text: triggers of one change merge
	// by it. An added or removed argument keeps its text as written, and so
	// does a nested dynamic block, whose iterator may be named local.
	if !s.baseAbsent && !s.headAbsent && (s.cat != CatDynamic || s.forEachOnly) {
		s.b, s.h, t.Inlined = inlinePair(v, s.b, s.h)
	}
	var okB, okH bool
	t.BaseExpr, okB = capped(s.b)
	t.HeadExpr, okH = capped(s.h)
	rb, rh := s.b, s.h
	if s.typeExpr {
		rb, rh = nil, nil
	}
	inputs, ctx := refs(rb, rh)
	t.ReferencedInputs = c.inputs(v, inputs)
	if s.gate != nil {
		gin, gctx := refs(s.gate.expr)
		expr, _ := capped(s.gate.expr)
		t.Gate = &Gate{Attribute: s.gate.attr, Expr: expr, ReferencedInputs: c.inputs(v, gin),
			ContextualRefs: append([]string{}, gctx...), Pure: isPure(s.gate.expr) && varsNamed(s.gate.expr)}
	}
	if name, ok := strings.CutPrefix(s.addr, "var."); ok {
		t.Declaration = declaration(v, name)
	}
	if c.schema != nil && s.res != nil && s.attr != "" {
		t.SchemaRequired = c.schemaRequired(s.res, s.attr)
	}
	t.ContextualRefs = append(t.ContextualRefs, ctx...)
	t.ContextualRefDetails = c.refDetails(path.Dir(s.file), rb, rh)
	t.Pure = (s.b != nil || s.h != nil) && isPure(s.b, s.h)
	t.Levels = []string{}
	switch {
	case s.levels != nil:
		t.Levels = append(t.Levels, s.levels...)
	case !s.noLevels:
		t.Levels = append(t.Levels, levelsOf[s.cat]...)
	}
	// Only the L1 sweep reads the expression text, so only an L1 trigger
	// says it was left out.
	if slices.Contains(t.Levels, LevelL1) {
		if !okB || !okH {
			reason = cmp.Or(reason, fmt.Sprintf("an expression is over %d bytes and is left out", maxExprBytes))
		}
		var why string
		if t.Cases, why = c.cases(t, path.Dir(s.file), s.b, s.h); why != "" {
			reason = strings.TrimPrefix(reason+"; "+why, "; ")
			if strings.HasSuffix(why, noInputStates) {
				t.Limit = LimitNoInputStates
			}
		}
	}
	if reason != "" {
		t.Reason = &reason
	}
	return t
}

// inputs gives each variable name its declared type, the head's first, and
// its declaration in the view's directory.
func (c *classifier) inputs(v [2]*view, names []string) []Input {
	out := []Input{}
	for _, name := range names {
		typ := ""
		if v[1] != nil {
			typ = v[1].vars[name]
		}
		if typ == "" && v[0] != nil {
			typ = v[0].vars[name]
		}
		b, h := typeKey(v[0], name), typeKey(v[1], name)
		out = append(out, Input{Name: name, Type: cmp.Or(typ, "any"), TypeChanged: b != "" && h != "" && b != h, Declaration: declaration(v, name)})
	}
	return out
}

// typeKey is the token sequence of a variable's type constraint, "any" when
// it has none, or "" when the view does not declare the variable. It reads
// the source: view.vars is one line, on which a comment would hide the rest.
func typeKey(v *view, name string) string {
	if v == nil || v.items["variable."+name] == nil {
		return ""
	}
	it := v.items["variable."+name]
	a := it.block.Body.Attributes["type"]
	if a == nil {
		return hclnorm.Key([]byte("any"), false)
	}
	return (&exprInfo{a.Expr, it.src}).key()
}

func compareTriggers(a, b Trigger) int {
	line := func(t Trigger) int {
		if t.Line == nil {
			return 0
		}
		return *t.Line
	}
	return cmp.Or(
		strings.Compare(a.File, b.File),
		cmp.Compare(line(a), line(b)),
		cmp.Compare(catRank[a.Category], catRank[b.Category]),
		strings.Compare(deref(a.Address), deref(b.Address)),
		strings.Compare(deref(a.Attribute), deref(b.Attribute)),
		strings.Compare(a.ChangeKind, b.ChangeKind),
		strings.Compare(deref(a.BaseExpr), deref(b.BaseExpr)),
		strings.Compare(deref(a.HeadExpr), deref(b.HeadExpr)),
		strings.Compare(deref(a.Reason), deref(b.Reason)),
	)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
