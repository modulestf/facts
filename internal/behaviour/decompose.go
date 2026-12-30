package behaviour

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/facts"
	"github.com/modulestf/facts/internal/hclnorm"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// Item kinds of a module view.
const (
	itemResource   = "resource"
	itemData       = "data"
	itemModule     = "module"
	itemVariable   = "variable"
	itemOutput     = "output"
	itemLocal      = "local"
	itemProvider   = "provider"
	itemTFVersion  = "tf-version"
	itemTFProvider = "tf-provider"
	itemTFOther    = "tf-other"
	itemMoved      = "moved"
	itemOther      = "other"
)

const (
	reasonMoved       = "a moved or renamed address needs prior state, so it stays unverifiable"
	reasonDescription = "a description is outside the subset of expressions the classifier supports there, a plain constant string at both revisions, so what the change does is not known"
	reasonApplyTime   = "a provisioner or connection runs at apply time, which no plan shows, so it stays unverifiable"
	reasonDataRead    = "a data source is not planned at L3: an unknown argument defers its read to apply, which L1 shows; " +
		"a deferral by depends_on or by a pending change of a dependency is not modelled, so no claim that the read is not deferred can verify"
)

// noNullBase are the names under which an absent argument is not a null:
// meta-arguments and blocks Terraform itself reads.
var noNullBase = map[string]bool{
	"count": true, "for_each": true, "depends_on": true, "provider": true, "lifecycle": true,
	"provisioner": true, "connection": true, "dynamic": true, "moved": true, "import": true,
	"removed": true, "check": true,
}

// nullFor is the null an absent argument reads as, as an expression.
func nullFor() *exprInfo {
	src := []byte("null")
	e, _ := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	return &exprInfo{e, src}
}

// item is one top-level unit of a module directory: a block, one local, or
// one entry of a terraform block.
type item struct {
	key, kind, addr string
	typ             string // resource or data source type
	file            string // path in the tree
	src             []byte
	block           *hclsyntax.Block
	attr            *hclsyntax.Attribute // a local or a terraform block argument
	norm            string
	bodyNorm        string // the body alone, for rename detection
}

func (it *item) line() int {
	if it.attr != nil {
		return it.attr.SrcRange.Start.Line
	}
	return it.block.TypeRange.Start.Line
}

// view is the parsed configuration of one module directory at one revision.
type view struct {
	requiredProviders int // the required_providers blocks seen; Terraform takes one
	items             map[string]*item
	vars              map[string]string // variable name -> type constraint text
	providers         map[string]string // local name -> source
	// defaults are the defaults of the variables whose default is a bare
	// literal: a quoted string with no interpolation or directive, true,
	// false or null.
	defaults map[string]CaseInput
	// files are the parsed .tf files of the directory; unwalked is set when
	// it also holds a .tf.json, .tofu or .tofu.json file, which is not
	// decomposed.
	files    []viewFile
	unwalked bool
	// inlined holds the locals resolved so far: see localText.
	inlined map[string]inlined
	// shown, fixed and chain hold what shownLocal, fixedLocal and chainLocal
	// decided so far.
	shown, fixed, chain map[string]bool
}

// viewFile is one parsed .tf file of a view.
type viewFile struct {
	path string
	body *hclsyntax.Body
}

// buildView parses the .tf files directly in dir. why is set when the
// directory cannot be decomposed: a file that is not a regular file (a link,
// a special file or one over the size limit), does not parse or is over a
// parser limit, or is an override file, or two units with one key. It reads
// every file, so why is the first cause and limit the Limit* token only when
// every cause it found is that one review tool limit.
func buildView(t *facts.Tree, dir string, lim facts.Limits) (v *view, why, limit string) {
	v = &view{items: map[string]*item{}, vars: map[string]string{}, providers: map[string]string{}, defaults: map[string]CaseInput{}, inlined: map[string]inlined{}, shown: map[string]bool{}, fixed: map[string]bool{}, chain: map[string]bool{}}
	if t == nil {
		return v, "", ""
	}
	var whys, limits []string
	refuse := func(w, l string) { whys, limits = append(whys, w), append(limits, l) }
	for _, e := range t.DirEntries(dir) {
		name := path.Base(e.Path)
		if !ignoredName(name) && (strings.HasSuffix(name, ".tf.json") || strings.HasSuffix(name, ".tofu") || strings.HasSuffix(name, ".tofu.json")) {
			v.unwalked = true
		}
		if !ignoredName(name) && overrideName(name) {
			refuse(e.Path+" is an override file, which merges into other blocks", "")
			continue
		}
		if ignoredName(name) || !strings.HasSuffix(name, ".tf") {
			continue
		}
		if e.Kind == facts.KindOversize {
			refuse(e.Path+" is "+facts.KindText(e.Kind), LimitFileSize)
			continue
		}
		if e.Kind != facts.KindFile {
			refuse(e.Path+" is "+facts.KindText(e.Kind), "")
			continue
		}
		body, err := facts.ParseBodyOnly(e.Path, e.Data, lim)
		if err != nil {
			if facts.IsLimitError(err) {
				refuse(e.Path+" is over a parser limit: "+err.Error(), LimitParser)
			} else {
				refuse(e.Path+" does not parse", "")
			}
			continue
		}
		if what := dropped(body, v); what != "" {
			refuse(e.Path+" holds "+what+", which is not compared", "")
			continue
		}
		v.files = append(v.files, viewFile{e.Path, body})
		for _, it := range fileItems(e.Path, e.Data, body, v) {
			if v.items[it.key] != nil {
				refuse(fmt.Sprintf("%s is declared twice", it.addr), "")
				continue
			}
			v.items[it.key] = it
		}
	}
	if len(whys) > 0 {
		return nil, whys[0], oneLimit(limits)
	}
	return v, "", ""
}

// dropped names what a file holds that fileItems does not keep, so a change to
// it would be lost, or "". v counts the
// required_providers blocks: a module has one.
func dropped(body *hclsyntax.Body, v *view) string {
	if len(body.Attributes) > 0 {
		return "an argument outside any block"
	}
	for _, b := range body.Blocks {
		switch b.Type {
		case "locals", "terraform", "moved":
			if len(b.Labels) > 0 {
				return "a " + b.Type + " block with a label"
			}
		}
		if b.Type == "locals" && len(b.Body.Blocks) > 0 {
			return "a block inside locals"
		}
		if b.Type != "terraform" {
			continue
		}
		for _, nb := range b.Body.Blocks {
			if nb.Type != "required_providers" {
				continue
			}
			if v.requiredProviders++; v.requiredProviders > 1 {
				return "a second required_providers block"
			}
			if len(nb.Labels) > 0 || len(nb.Body.Blocks) > 0 {
				return "a required_providers block with a label or a block"
			}
		}
	}
	return ""
}

// oneLimit returns the token when every cause has that one review tool
// limit, else "".
func oneLimit(limits []string) string {
	first := ""
	for i, l := range limits {
		if i == 0 {
			first = l
		} else if l != first {
			return ""
		}
	}
	return first
}

// fileItems splits one file into items, and records its variable types and
// provider sources in v.
func fileItems(file string, src []byte, body *hclsyntax.Body, v *view) []*item {
	var out []*item
	blk := func(b *hclsyntax.Block, key, kind, addr string) *item {
		it := &item{key: key, kind: kind, addr: addr, file: file, src: src, block: b,
			norm:     hclnorm.Key(b.Range().SliceBytes(src), true),
			bodyNorm: hclnorm.Key(b.Body.Range().SliceBytes(src), true)}
		out = append(out, it)
		return it
	}
	attrItem := func(a *hclsyntax.Attribute, key, kind, addr string) {
		out = append(out, &item{key: key, kind: kind, addr: addr, file: file, src: src, attr: a,
			norm: hclnorm.Key(a.SrcRange.SliceBytes(src), true)})
	}
	for _, b := range body.Blocks {
		labels := strings.Join(b.Labels, ".")
		switch {
		case b.Type == "resource" && len(b.Labels) == 2:
			blk(b, "resource."+labels, itemResource, labels).typ = b.Labels[0]
		case b.Type == "data" && len(b.Labels) == 2:
			blk(b, "data."+labels, itemData, "data."+labels).typ = b.Labels[0]
		case b.Type == "module" && len(b.Labels) == 1:
			blk(b, "module."+labels, itemModule, "module."+labels)
		case b.Type == "variable" && len(b.Labels) == 1:
			blk(b, "variable."+labels, itemVariable, "var."+labels)
			v.vars[labels] = "any"
			if a := b.Body.Attributes["type"]; a != nil {
				v.vars[labels] = strings.Join(strings.Fields(string(a.Expr.Range().SliceBytes(src))), " ")
			}
			if a := b.Body.Attributes["default"]; a != nil {
				if in, ok := bareLiteral(a.Expr, src); ok {
					v.defaults[labels] = in
				}
			}
		case b.Type == "output" && len(b.Labels) == 1:
			blk(b, "output."+labels, itemOutput, "output."+labels)
		case b.Type == "locals":
			for _, name := range sortedAttrNames(b.Body) {
				attrItem(b.Body.Attributes[name], "local."+name, itemLocal, "local."+name)
			}
		case b.Type == "provider" && len(b.Labels) == 1:
			addr := "provider." + labels
			if a := b.Body.Attributes["alias"]; a != nil {
				addr += "." + aliasName(a, src)
			}
			blk(b, addr, itemProvider, addr)
		case b.Type == "terraform":
			out = append(out, terraformItems(file, src, b, v)...)
		case b.Type == "moved":
			to := ""
			if a := b.Body.Attributes["to"]; a != nil {
				to = string(a.Expr.Range().SliceBytes(src))
			}
			blk(b, "moved:"+hclnorm.Key(b.Body.Range().SliceBytes(src), true), itemMoved, to)
		default:
			addr := strings.TrimSuffix(b.Type+"."+labels, ".")
			blk(b, "other:"+hclnorm.Key(b.Range().SliceBytes(src), true), itemOther, addr)
		}
	}
	return out
}

func aliasName(a *hclsyntax.Attribute, src []byte) string {
	if parts, ok := templateParts(a.Expr); ok {
		if s, static := literalPrefix(parts); static {
			return s
		}
	}
	return string(a.Expr.Range().SliceBytes(src))
}

// terraformItems splits a terraform block into required_version, one item
// per required provider, and one per other argument or nested block.
func terraformItems(file string, src []byte, b *hclsyntax.Block, v *view) []*item {
	var out []*item
	add := func(a *hclsyntax.Attribute, blk *hclsyntax.Block, key, kind string) {
		it := &item{key: key, kind: kind, addr: "terraform", file: file, src: src, attr: a, block: blk}
		if a != nil {
			it.norm = hclnorm.Key(a.SrcRange.SliceBytes(src), true)
		} else {
			it.norm = hclnorm.Key(blk.Range().SliceBytes(src), true)
		}
		out = append(out, it)
	}
	for _, name := range sortedAttrNames(b.Body) {
		kind := itemTFOther
		if name == "required_version" {
			kind = itemTFVersion
		}
		add(b.Body.Attributes[name], nil, "terraform:"+name, kind)
	}
	for _, nb := range b.Body.Blocks {
		if nb.Type != "required_providers" {
			add(nil, nb, "terraform:"+nb.Type+"."+strings.Join(nb.Labels, "."), itemTFOther)
			continue
		}
		for _, name := range sortedAttrNames(nb.Body) {
			a := nb.Body.Attributes[name]
			add(a, nil, "terraform:required_providers."+name, itemTFProvider)
			if src := objectField(a.Expr, "source"); src != nil {
				if parts, ok := templateParts(src); ok {
					if s, static := literalPrefix(parts); static {
						v.providers[name] = s
					}
				}
			}
		}
	}
	return out
}

// objectField returns the value of key in an object constructor.
func objectField(e hclsyntax.Expression, key string) hclsyntax.Expression {
	o, ok := unwrap(e).(*hclsyntax.ObjectConsExpr)
	if !ok {
		return nil
	}
	for _, it := range o.Items {
		if k, ok := it.KeyExpr.(*hclsyntax.ObjectConsKeyExpr); ok {
			if st, ok := k.Wrapped.(*hclsyntax.ScopeTraversalExpr); ok && len(st.Traversal) == 1 && st.Traversal.RootName() == key {
				return it.ValueExpr
			}
			if parts, ok := templateParts(k.Wrapped); ok {
				if s, static := literalPrefix(parts); static && s == key {
					return it.ValueExpr
				}
			}
		}
	}
	return nil
}

// spec is a trigger being built.
type spec struct {
	file        string
	line        int // 0 for a change to a file as a whole
	cat, kind   string
	addr, attr  string
	b, h        *exprInfo
	reason      string
	limit       string // the Limit* token of a refusal a review tool limit caused
	noLevels    bool
	levels      []string // overrides the category's levels when set
	forEachOnly bool
	// typeExpr marks b and h as type constraints: their keywords, such as
	// string or bool, are no references.
	typeExpr bool
	// baseAbsent and headAbsent mark a side whose expression is the null
	// of an absent provider attribute.
	baseAbsent, headAbsent bool
	// rng is the head source the trigger stands for: a read of a variable
	// inside it is evaluated with it. Unset where no evaluation covers it.
	rng *hcl.Range
	// variable is the block of a variable the change adds.
	variable *item
	// gate is the count or for_each of a managed resource the change adds.
	gate *gateSpec
	// res is the resource or data source the argument or block belongs to,
	// for its schema lookup.
	res *resourceCtx
	// sid numbers the spec; follows are the sids of the specs whose state
	// this one follows, non-nil for a follower.
	sid     int
	follows []int
}

// gateSpec is the count or for_each argument of an added resource.
type gateSpec struct {
	attr string
	expr *exprInfo
}

// decomposer compares the base and head views of one directory.
type decomposer struct {
	c          *classifier
	base, head *view
	out        []spec
}

func (d *decomposer) add(s spec) { d.out = append(d.out, s) }

// compare emits a spec for every AST-level change of the directory.
func (d *decomposer) compare() {
	keys := map[string]bool{}
	for k := range d.base.items {
		keys[k] = true
	}
	for k := range d.head.items {
		keys[k] = true
	}
	var gone, added []*item
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		b, h := d.base.items[k], d.head.items[k]
		switch {
		case b == nil:
			added = append(added, h)
		case h == nil:
			gone = append(gone, b)
		case b.norm != h.norm:
			d.pair(b, h)
		}
	}
	gone, added = d.renames(gone, added)
	for _, b := range gone {
		d.alone(b, KindRemoved)
	}
	for _, h := range added {
		d.alone(h, KindAdded)
	}
	d.checkConditions()
}

// renames pairs a removed and an added resource, data source or module of
// one type with the same body: an address rename with no moved block.
func (d *decomposer) renames(gone, added []*item) ([]*item, []*item) {
	var left []*item
	for _, b := range gone {
		i := slices.IndexFunc(added, func(h *item) bool {
			return h.kind == b.kind && h.typ == b.typ && h.bodyNorm == b.bodyNorm &&
				(b.kind == itemResource || b.kind == itemData || b.kind == itemModule)
		})
		if i < 0 {
			left = append(left, b)
			continue
		}
		h := added[i]
		added = slices.Delete(added, i, i+1)
		d.add(spec{file: h.file, line: h.line(), cat: CatMoved, kind: KindRenamed, addr: h.addr,
			reason: reasonMoved, noLevels: true})
	}
	return left, added
}

// alone handles an item at one revision only.
func (d *decomposer) alone(it *item, kind string) {
	s := spec{file: it.file, line: it.line(), kind: kind, addr: it.addr}
	x := func(a *hclsyntax.Attribute) *exprInfo {
		if a == nil {
			return nil
		}
		return &exprInfo{a.Expr, it.src}
	}
	var e *exprInfo
	switch it.kind {
	case itemResource, itemData, itemModule:
		s.cat = CatResourceAddRemove
		s.rng = new(it.block.Range())
		if kind == KindAdded {
			s.reason = d.showsWhole(it.block)
		}
		if it.kind == itemResource && kind == KindAdded {
			// Terraform refuses a block with both, so neither is the gate.
			c, f := it.block.Body.Attributes["count"], it.block.Body.Attributes["for_each"]
			switch {
			case c != nil && f == nil:
				s.gate = &gateSpec{attr: "count", expr: x(c)}
			case f != nil && c == nil:
				s.gate = &gateSpec{attr: "for_each", expr: x(f)}
			}
		}
	case itemLocal:
		s.cat, e = CatLocalsOutputs, x(it.attr)
		s.rng = new(it.attr.SrcRange)
	case itemOutput:
		s.cat, s.attr, e = CatLocalsOutputs, "value", x(it.block.Body.Attributes["value"])
		if a := it.block.Body.Attributes["value"]; a != nil {
			s.rng = new(a.SrcRange)
		}
		if kind == KindAdded && d.c.addedOutputCovered(it.file) {
			// It has no base to differ from, and nothing calls the example or
			// reads the file:
			// the example's own plan evaluates it.
			s.levels = []string{LevelL4}
		}
	case itemVariable:
		s.cat = CatUnclassified
		if kind == KindAdded {
			s.variable = it
		}
	case itemTFVersion:
		s.cat, s.attr, e = CatVersionFloor, "required_version", x(it.attr)
	case itemTFProvider:
		s.cat, s.attr, e = CatUnclassified, "required_providers."+it.attr.Name, x(it.attr)
	case itemMoved:
		s.cat, s.reason, s.noLevels = CatMoved, reasonMoved, true
	default:
		s.cat = CatUnclassified
	}
	if (it.kind == itemVariable || it.kind == itemOutput) && !constantDescription(it) {
		s.variable, s.levels, s.reason, s.noLevels = nil, nil, reasonDescription, true
	}
	if kind == KindRemoved {
		s.b, s.rng = e, nil // a base range holds no head read
	} else {
		s.h = e
	}
	d.add(s)
}

// pair handles an item at both revisions whose source differs.
func (d *decomposer) pair(b, h *item) {
	switch b.kind {
	case itemResource, itemData:
		local, baseLocal := providerLocal(h), providerLocal(b)
		ctx := &resourceCtx{mode: b.kind, typ: b.typ, source: facts.ProviderKey(cmp.Or(d.head.providers[local], local)),
			baseSource:         facts.ProviderKey(cmp.Or(d.base.providers[baseLocal], baseLocal)),
			requirementChanged: baseLocal != local || requirement(d.base, baseLocal) != requirement(d.head, local)}
		d.body(b, h, b.block.Body, h.block.Body, nil, true, ctx)
	case itemLocal:
		bx, hx := &exprInfo{b.attr.Expr, b.src}, &exprInfo{h.attr.Expr, h.src}
		d.add(spec{file: h.file, line: h.line(), cat: classify(bx, hx, CatLocalsOutputs), kind: KindModified,
			addr: h.addr, b: bx, h: hx, rng: new(h.attr.SrcRange)})
	case itemTFVersion:
		d.add(spec{file: h.file, line: h.line(), cat: CatVersionFloor, kind: KindModified, addr: "terraform",
			attr: "required_version", b: &exprInfo{b.attr.Expr, b.src}, h: &exprInfo{h.attr.Expr, h.src}})
	case itemTFProvider:
		cat := CatUnclassified
		if onlyVersionDiffers(b, h) {
			cat = CatVersionFloor
		}
		d.add(spec{file: h.file, line: h.line(), cat: cat, kind: KindModified, addr: "terraform",
			attr: "required_providers." + h.attr.Name, b: &exprInfo{b.attr.Expr, b.src}, h: &exprInfo{h.attr.Expr, h.src}})
	case itemTFOther, itemOther, itemMoved:
		d.add(spec{file: h.file, line: h.line(), cat: CatUnclassified, kind: KindModified, addr: h.addr})
	default: // module, variable, output, provider
		d.body(b, h, b.block.Body, h.block.Body, nil, true, nil)
	}
}

// onlyVersionDiffers reports a required provider whose source is unchanged
// and whose version constraint changed.
func onlyVersionDiffers(b, h *item) bool {
	key := func(it *item, field string) string {
		if e := objectField(it.attr.Expr, field); e != nil {
			return (&exprInfo{e, it.src}).key()
		}
		return ""
	}
	return key(b, "source") == key(h, "source") && key(b, "version") != key(h, "version")
}

// resourceCtx is the resource or data source a body belongs to.
type resourceCtx struct {
	mode, typ, source string
	baseSource        string // the provider source at the base
	// requirementChanged is set when the provider's required_providers
	// entry, or its local name, differs between the revisions: the one
	// schema given cannot stand for both.
	requirementChanged bool
	mayMerge           bool // a set can merge this block or one above it with a sibling
}

// requirement is the required_providers entry of a provider local name in a
// view, normalised, or "" when there is none.
func requirement(v *view, local string) string {
	if it := v.items["terraform:required_providers."+local]; it != nil {
		return it.norm
	}
	return ""
}

// asBlock reports a body that writes name in block syntax, as a nested
// block or a dynamic block: an attribute as blocks, which is not absent.
func asBlock(b *hclsyntax.Body, name string) bool {
	g := groups(b)
	return len(g[name]) > 0 || len(g["dynamic."+name]) > 0
}

// providerLocal is the provider local name of a resource: its provider
// argument's first name, else its type's prefix.
func providerLocal(it *item) string {
	local, _, _ := strings.Cut(it.typ, "_")
	if a := it.block.Body.Attributes["provider"]; a != nil {
		if st, ok := a.Expr.(*hclsyntax.ScopeTraversalExpr); ok {
			local = st.Traversal.RootName()
		}
	}
	return local
}

// attrCategory is the category an argument of the item's kind forces, or ""
// to classify its expressions. skip is set for an argument whose change has
// no effect on behaviour while its value is a constant string.
func attrCategory(kind, name string, top bool) (cat string, skip bool) {
	if !top {
		return "", false
	}
	switch kind {
	case itemVariable:
		switch name {
		case "description":
			return CatTypeValidation, true
		case "default":
			return CatDefault, false
		}
		return CatTypeValidation, false
	case itemOutput:
		if name == "description" {
			return CatLocalsOutputs, true
		}
		if name != "value" {
			return CatLocalsOutputs, false
		}
	case itemModule:
		switch name {
		case "source", "version":
			return CatNonHCL, false
		case "depends_on", "providers":
			return CatUnclassified, false
		}
	case itemResource, itemData:
		if name == "depends_on" || name == "provider" {
			return CatUnclassified, false
		}
	}
	if name == "count" || name == "for_each" {
		return CatCountForEach, false
	}
	return "", false
}

// constantString reports an expression facts.Constant accepts whose value converts
// to a string, or none at all: the subset of descriptions the classifier
// supports. It cannot say what any other does.
func constantString(x *exprInfo) bool {
	if x == nil {
		return true
	}
	v, ok := facts.Constant(x.expr)
	if !ok || v.IsNull() {
		return false
	}
	_, err := convert.Convert(v, cty.String)
	return err == nil
}

// constantDescription reports a block whose description, if any, is constant.
func constantDescription(it *item) bool {
	a := it.block.Body.Attributes["description"]
	return a == nil || constantString(&exprInfo{a.Expr, it.src})
}

// fallbackOf is the category of a changed expression of the item's kind
// that is no wrapper, conditional or literal change.
func fallbackOf(kind string) string {
	if kind == itemOutput || kind == itemLocal {
		return CatLocalsOutputs
	}
	return CatUnclassified
}

// classify picks the category of a changed expression.
func classify(b, h *exprInfo, fallback string) string {
	switch {
	case b != nil && h != nil && isWrapperChange(b, h):
		return CatWrapper
	case isConditional(b) || isConditional(h):
		return CatCountForEach
	case isLiteral(b) && isLiteral(h):
		return CatLiteral
	}
	return fallback
}

// body compares two bodies of an item, nested at prefix. ctx is set for a
// resource or data source body, whose attributes may be Optional+Computed.
func (d *decomposer) body(bi, hi *item, bb, hb *hclsyntax.Body, prefix []string, top bool, ctx *resourceCtx) {
	names := map[string]bool{}
	if bb != nil {
		for n := range bb.Attributes {
			names[n] = true
		}
	}
	if hb != nil {
		for n := range hb.Attributes {
			names[n] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		var bx, hx *exprInfo
		if bb != nil && bb.Attributes[name] != nil {
			bx = &exprInfo{bb.Attributes[name].Expr, bi.src}
		}
		if hb != nil && hb.Attributes[name] != nil {
			hx = &exprInfo{hb.Attributes[name].Expr, hi.src}
		}
		if bx != nil && hx != nil && bx.key() == hx.key() {
			continue
		}
		cat, skip := attrCategory(bi.kind, name, top)
		if skip {
			if !constantString(bx) || !constantString(hx) {
				s := d.at(bi, hi, bb, hb, name, bx, hx)
				s.cat, s.attr, s.rng, s.reason, s.noLevels = cat, name, nil, reasonDescription, true
				d.add(s)
			}
			continue
		}
		forced := cat != ""
		if !forced {
			cat = classify(bx, hx, fallbackOf(bi.kind))
		}
		p := append(slices.Clone(prefix), name)
		s := d.at(bi, hi, bb, hb, name, bx, hx)
		s.cat, s.attr, s.res = cat, strings.Join(p, "."), ctx
		s.typeExpr = top && bi.kind == itemVariable && name == "type"
		if top && (name == "count" || name == "for_each") &&
			(bi.kind == itemResource || bi.kind == itemData || bi.kind == itemModule) {
			// The instances a block plans: terraform test plans them too.
			s.levels = []string{LevelL1, LevelL2}
		}
		// After the category: the null of an absent attribute changes no
		// category and no level.
		// A side that writes the name in block syntax is not absent.
		blocks := bx == nil && asBlock(bb, name) || hx == nil && asBlock(hb, name)
		if (bx == nil) != (hx == nil) && bb != nil && hb != nil && !blocks && !slices.ContainsFunc(p, func(n string) bool { return noNullBase[n] }) &&
			d.c.absentIsNull(ctx, p) {
			if bx == nil {
				s.b, s.baseAbsent = nullFor(), true
			} else {
				s.h, s.headAbsent = nullFor(), true
			}
		}
		if ctx != nil && !forced && slices.Contains(levelsOf[cat], LevelL4) {
			s.reason = d.showsArg(bx, hx, len(prefix) > 0, d.c.argumentShape(ctx, p))
			if ctx.mayMerge && s.reason == "" {
				s.reason = reasonSiblings
			}
			if blocks && s.reason == "" {
				// The planned name can be that of the block.
				s.reason = reasonBlock
			}
		}
		d.add(s)
		s.levels = nil
		switch {
		case ctx == nil || forced:
		case ctx.mode == itemData:
			// No prior state: an unknown argument defers the read, which L1
			// shows; L3 plans no data source. Two sides with the same
			// known-atoms are known or unknown alike, so the deferral cannot
			// differ; the L4 trigger above still needs the plan.
			if (!isLiteral(bx) || !isLiteral(hx)) &&
				(bx == nil || hx == nil || !sameKnown(bx, hx)) {
				s.cat, s.reason, s.levels = CatUnknownPropagation, reasonDataRead, []string{LevelL1}
				d.add(s)
			}
		case hx == nil || !isLiteral(bx) || !isLiteral(hx):
			// The same expression once each revision's locals are in place
			// is known or unknown alike.
			if bx != nil && hx != nil {
				if ib, ih, _ := inlinePair([2]*view{d.base, d.head}, bx, hx); ib.key() == ih.key() {
					break
				}
			}
			if emit, why := d.c.optionalComputed(ctx, p); emit {
				s.cat, s.reason = CatUnknownPropagation, why
				d.add(s)
			}
		}
	}
	d.blocks(bi, hi, bb, hb, prefix, top, ctx)
}

// at places a change to the argument name: at the head when it is there,
// else at the base.
func (d *decomposer) at(bi, hi *item, bb, hb *hclsyntax.Body, name string, bx, hx *exprInfo) spec {
	s := spec{addr: hi.addr, b: bx, h: hx, kind: KindModified}
	if hx == nil {
		s.file, s.line, s.kind = bi.file, bb.Attributes[name].SrcRange.Start.Line, KindRemoved
		return s
	}
	s.file, s.line = hi.file, hb.Attributes[name].SrcRange.Start.Line
	s.rng = new(hb.Attributes[name].SrcRange)
	if bx == nil {
		s.kind = KindAdded
	}
	return s
}

// groupKey groups nested blocks for comparison.
func groupKey(b *hclsyntax.Block) string {
	switch {
	case b.Type == "dynamic" && len(b.Labels) == 1:
		return "dynamic." + b.Labels[0]
	case b.Type == "provisioner" && len(b.Labels) == 1:
		return "provisioner." + b.Labels[0]
	}
	return b.Type
}

func groups(b *hclsyntax.Body) map[string][]*hclsyntax.Block {
	g := map[string][]*hclsyntax.Block{}
	if b == nil {
		return g
	}
	for _, nb := range b.Blocks {
		g[groupKey(nb)] = append(g[groupKey(nb)], nb)
	}
	return g
}

// blocks compares the nested blocks of two bodies, group by group, in
// order within a group.
func (d *decomposer) blocks(bi, hi *item, bb, hb *hclsyntax.Body, prefix []string, top bool, ctx *resourceCtx) {
	bg, hg := groups(bb), groups(hb)
	keys := map[string]bool{}
	for k := range bg {
		keys[k] = true
	}
	for k := range hg {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		bl, hl := bg[k], hg[k]
		attr := strings.Join(append(slices.Clone(prefix), k), ".")
		first, kind, same := firstDiff(bi.src, hi.src, bl, hl)
		if same {
			continue
		}
		n := len(d.out)
		unshown := reasonBlock
		// A block in place of an argument of its name is not an added one.
		if len(prefix) == 0 && ctx != nil && bb.Attributes[strings.TrimPrefix(k, "dynamic.")] == nil && planShowsBlock(bg, hg, k) {
			unshown = d.showsBlock(bi.src, hi.src, first.base, first.head, ctx)
		}
		s := spec{addr: hi.addr, attr: attr, kind: kind, res: ctx}
		s.file, s.line = hi.file, 0
		if first.head != nil {
			s.line = first.head.TypeRange.Start.Line
		} else {
			s.file, s.line = bi.file, first.base.TypeRange.Start.Line
		}
		switch {
		case strings.HasPrefix(k, "dynamic."):
			s.cat = CatDynamic
			if onlyForEach(bi.src, hi.src, bl, hl) {
				// Only the for_each changed: L1 evaluates it.
				s.levels, s.forEachOnly = []string{LevelL1}, true
			} else if p, kind, ok := soleDiff(bi.src, hi.src, bl, hl); ok {
				// A change inside nested dynamic blocks is placed at the
				// innermost one that holds all of it. It stays L4 and is never
				// for_each_only, even when only that block's for_each changed:
				// the for_each of an inner block reads the iterator around it,
				// which no L1 case stands in for.
				if inner, p, kind := narrow(bi.src, hi.src, p, kind); len(inner) > 0 {
					first, s.kind = p, kind
					s.attr = strings.Join(append([]string{attr}, inner...), ".")
					if p.head != nil {
						s.file, s.line = hi.file, p.head.TypeRange.Start.Line
					} else {
						s.file, s.line = bi.file, p.base.TypeRange.Start.Line
					}
				}
			}
			s.b, s.h = forEachOf(first.base, bi.src), forEachOf(first.head, hi.src)
			if !s.forEachOnly {
				s.reason = unshown
			}
			switch {
			case s.forEachOnly:
				s.rng = new(first.head.Body.Attributes["for_each"].SrcRange)
			case first.head != nil:
				s.rng = new(first.head.Range())
			}
			d.add(s)
		case strings.HasPrefix(k, "provisioner.") || k == "connection":
			s.cat, s.reason, s.noLevels = CatUnclassified, reasonApplyTime, true
			d.add(s)
		case relabelled(bl, hl) || k == "lifecycle" && max(len(bl), len(hl)) > 1:
			s.cat = CatUnclassified
			if ctx != nil {
				s.reason = unshown
			}
			d.add(s)
		case k == "lifecycle" && top && (bi.kind == itemResource || bi.kind == itemData):
			d.flat(bi, hi, bodyOf(first.base), bodyOf(first.head), CatLifecycle, attr)
		case bi.kind == itemVariable && k == "validation" && top:
			s.cat = CatTypeValidation
			s.b, s.h = conditionOf(first.base, bi.src), conditionOf(first.head, hi.src)
			if s.h != nil {
				s.rng = new(s.h.expr.Range())
			}
			d.add(s)
		case bi.kind == itemOutput && top:
			s.cat = CatLocalsOutputs
			d.add(s)
		case first.base != nil && first.head != nil && (bi.kind == itemResource || bi.kind == itemData):
			path := append(slices.Clone(prefix), k)
			child := *ctx
			child.mayMerge = ctx.mayMerge || d.c.mayMerge(ctx, path, bg, hg)
			for i := range min(len(bl), len(hl)) {
				d.body(bi, hi, bl[i].Body, hl[i].Body, path, false, &child)
			}
			for _, extra := range extras(bl, hl) {
				e := s
				e.kind = extra.kind
				if extra.head != nil {
					e.file, e.line = hi.file, extra.head.TypeRange.Start.Line
					e.rng = new(extra.head.Range())
				} else {
					e.file, e.line = bi.file, extra.base.TypeRange.Start.Line
				}
				e.cat = CatUnclassified
				e.reason = unshown
				d.add(e)
			}
		default:
			s.cat = CatUnclassified
			if ctx != nil {
				s.reason = unshown
			}
			d.add(s)
		}
		// Every difference is a trigger, whatever the cases above make of the
		// group: an empty block has no
		// argument to name.
		if len(d.out) == n && canonicalBlocks(bl, bi.src) != canonicalBlocks(hl, hi.src) {
			s.cat = CatUnclassified
			d.add(s)
		}
	}
	d.order(hi, bb, hb, prefix, ctx)
}

// order emits a trigger for blocks of one type whose order across the group
// keys of groups changed, which a comparison group by group does not see: a
// dynamic block moved across a static one makes the elements of a list block
// in another order, and provisioners run in the order they are written. A
// block added or removed has a trigger of its own.
func (d *decomposer) order(hi *item, bb, hb *hclsyntax.Body, prefix []string, ctx *resourceCtx) {
	bo, besc := blockOrder(bb)
	ho, hesc := blockOrder(hb)
	for _, typ := range slices.Sorted(maps.Keys(ho)) {
		b, h := bo[typ], ho[typ]
		if len(b) != len(h) {
			continue
		}
		// A "_" block can hold any type, so a move across one counts, unless
		// one is added or removed.
		moved := slices.IndexFunc(h, func(p placed) bool {
			q := b[0]
			b = b[1:]
			return p.key != q.key || besc == hesc && p.escapes != q.escapes
		})
		if moved < 0 || !slices.Equal(sortedKeys(bo[typ]), sortedKeys(h)) {
			continue
		}
		s := spec{file: hi.file, line: h[moved].line, cat: CatDynamic, kind: KindModified, addr: hi.addr,
			attr: strings.Join(append(slices.Clone(prefix), h[moved].key), "."), res: ctx, reason: reasonBlock}
		if typ == "provisioner" {
			s.cat, s.reason, s.noLevels = CatUnclassified, reasonApplyTime, true
		}
		d.add(s)
	}
}

// placed is one block in the order of its body.
type placed struct {
	key     string // its group key
	line    int
	escapes int // the "_" blocks before it
}

func sortedKeys(ps []placed) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.key)
	}
	slices.Sort(out)
	return out
}

// blockOrder lists the blocks of a body by the type of block they make, in
// source order, and counts its "_" blocks.
func blockOrder(b *hclsyntax.Body) (map[string][]placed, int) {
	out, escapes := map[string][]placed{}, 0
	if b == nil {
		return out, 0
	}
	for _, nb := range b.Blocks {
		typ := nb.Type
		switch {
		case typ == "_":
			escapes++
			continue
		case typ == "dynamic" && len(nb.Labels) == 1:
			typ = nb.Labels[0]
		}
		out[typ] = append(out[typ], placed{groupKey(nb), nb.TypeRange.Start.Line, escapes})
	}
	return out, escapes
}

// canonicalBlocks is a key of a list of blocks that leaves out layout,
// comments, the order of arguments and the order of blocks of other types.
func canonicalBlocks(bl []*hclsyntax.Block, src []byte) string {
	var b strings.Builder
	for _, nb := range bl {
		fmt.Fprintf(&b, "%q%q{%s", nb.Type, nb.Labels, withoutAttr(nb.Body, "", src, false))
		g := groups(nb.Body)
		for _, k := range slices.Sorted(maps.Keys(g)) {
			b.WriteString(canonicalBlocks(g[k], src))
		}
		b.WriteString("}")
	}
	return b.String()
}

// relabelled reports two lists of nested blocks with other labels at one
// position, which a comparison of their bodies does not see.
func relabelled(bl, hl []*hclsyntax.Block) bool {
	for i := range min(len(bl), len(hl)) {
		if !slices.Equal(bl[i].Labels, hl[i].Labels) {
			return true
		}
	}
	return false
}

// onlyForEach reports two lists of one dynamic block group that differ
// only in the for_each of one block: same labels, iterator, content and
// every other argument and nested block.
func onlyForEach(bsrc, hsrc []byte, bl, hl []*hclsyntax.Block) bool {
	if len(bl) != len(hl) {
		return false
	}
	changed := 0
	for i := range bl {
		b, h := bl[i], hl[i]
		if hclnorm.Key(b.Range().SliceBytes(bsrc), true) == hclnorm.Key(h.Range().SliceBytes(hsrc), true) {
			continue
		}
		changed++
		bf, hf := b.Body.Attributes["for_each"], h.Body.Attributes["for_each"]
		if changed > 1 || bf == nil || hf == nil || !slices.Equal(b.Labels, h.Labels) ||
			withoutAttr(b.Body, "for_each", bsrc, true) != withoutAttr(h.Body, "for_each", hsrc, true) {
			return false
		}
	}
	return changed == 1
}

// soleDiff returns the one position at which two block lists differ, and
// false when they are the same or differ at more than one position.
func soleDiff(bsrc, hsrc []byte, bl, hl []*hclsyntax.Block) (blockPair, string, bool) {
	p, kind, same := firstDiff(bsrc, hsrc, bl, hl)
	if same {
		return p, kind, false
	}
	if kind != KindModified {
		return p, kind, max(len(bl), len(hl))-min(len(bl), len(hl)) == 1
	}
	if len(bl) != len(hl) {
		return p, kind, false
	}
	n := 0
	for i := range bl {
		if hclnorm.Key(bl[i].Range().SliceBytes(bsrc), true) != hclnorm.Key(hl[i].Range().SliceBytes(hsrc), true) {
			n++
		}
	}
	return p, kind, n == 1
}

// narrow follows a change of two dynamic blocks into their content while
// the blocks agree in labels and arguments and the content differs in one
// inner dynamic block alone: see innerChange. It returns the group keys it
// passed and the innermost position with its change kind.
func narrow(bsrc, hsrc []byte, p blockPair, kind string) ([]string, blockPair, string) {
	var keys []string
	for kind == KindModified && slices.Equal(p.base.Labels, p.head.Labels) &&
		withoutAttr(p.base.Body, "", bsrc, false) == withoutAttr(p.head.Body, "", hsrc, false) {
		bc, hc := contentOf(p.base), contentOf(p.head)
		if bc == nil || hc == nil {
			break
		}
		in, np, nk, ok := innerChange(bsrc, hsrc, bc, hc)
		if !ok {
			break
		}
		keys, p, kind = append(keys, in...), np, nk
	}
	return keys, p, kind
}

// innerChange finds the one dynamic block that holds every difference of two
// bodies: in one block group alone, at one position, reached through static
// blocks that agree in labels and arguments. It returns the group keys to it.
func innerChange(bsrc, hsrc []byte, bb, hb *hclsyntax.Body) (keys []string, p blockPair, kind string, ok bool) {
	for withoutAttr(bb, "", bsrc, false) == withoutAttr(hb, "", hsrc, false) {
		bg, hg := groups(bb), groups(hb)
		var changed []string
		for k := range bg {
			if _, _, same := firstDiff(bsrc, hsrc, bg[k], hg[k]); !same {
				changed = append(changed, k)
			}
		}
		for k := range hg {
			if bg[k] == nil {
				changed = append(changed, k)
			}
		}
		if len(changed) != 1 {
			break
		}
		k := changed[0]
		if p, kind, ok = soleDiff(bsrc, hsrc, bg[k], hg[k]); !ok {
			break
		}
		keys = append(keys, k)
		if strings.HasPrefix(k, "dynamic.") {
			return keys, p, kind, true
		}
		if kind != KindModified || !slices.Equal(p.base.Labels, p.head.Labels) {
			break
		}
		bb, hb = p.base.Body, p.head.Body
	}
	return nil, blockPair{}, "", false
}

// contentOf is the body of a dynamic block's content block when that is
// its only nested block.
func contentOf(b *hclsyntax.Block) *hclsyntax.Body {
	if len(b.Body.Blocks) != 1 || b.Body.Blocks[0].Type != "content" || len(b.Body.Blocks[0].Labels) != 0 {
		return nil
	}
	return b.Body.Blocks[0].Body
}

// withoutAttr is a key of a body's arguments but one, and, with blocks
// set, its nested blocks.
func withoutAttr(b *hclsyntax.Body, skip string, src []byte, blocks bool) string {
	var parts []string
	for _, name := range sortedAttrNames(b) {
		if name != skip {
			parts = append(parts, name+"="+hclnorm.Key(b.Attributes[name].Expr.Range().SliceBytes(src), false))
		}
	}
	for _, nb := range b.Blocks {
		if blocks {
			parts = append(parts, hclnorm.Key(nb.Range().SliceBytes(src), true))
		}
	}
	return strings.Join(parts, "\x00")
}

// blockPair is one position of a block group at each revision.
type blockPair struct {
	base, head *hclsyntax.Block
	kind       string
}

// firstDiff returns the first position at which two block lists differ,
// and whether they are the same.
func firstDiff(bsrc, hsrc []byte, bl, hl []*hclsyntax.Block) (blockPair, string, bool) {
	for i := range max(len(bl), len(hl)) {
		var p blockPair
		if i < len(bl) {
			p.base = bl[i]
		}
		if i < len(hl) {
			p.head = hl[i]
		}
		switch {
		case p.base == nil:
			return p, KindAdded, false
		case p.head == nil:
			return p, KindRemoved, false
		case hclnorm.Key(p.base.Range().SliceBytes(bsrc), true) != hclnorm.Key(p.head.Range().SliceBytes(hsrc), true):
			return p, KindModified, false
		}
	}
	return blockPair{}, "", true
}

// extras are the blocks past the shorter of two lists.
func extras(bl, hl []*hclsyntax.Block) []blockPair {
	var out []blockPair
	for i := len(hl); i < len(bl); i++ {
		out = append(out, blockPair{base: bl[i], kind: KindRemoved})
	}
	for i := len(bl); i < len(hl); i++ {
		out = append(out, blockPair{head: hl[i], kind: KindAdded})
	}
	return out
}

func bodyOf(b *hclsyntax.Block) *hclsyntax.Body {
	if b == nil {
		return nil
	}
	return b.Body
}

func forEachOf(b *hclsyntax.Block, src []byte) *exprInfo {
	if b == nil || b.Body.Attributes["for_each"] == nil {
		return nil
	}
	return &exprInfo{b.Body.Attributes["for_each"].Expr, src}
}

func conditionOf(b *hclsyntax.Block, src []byte) *exprInfo {
	if b == nil || b.Body.Attributes["condition"] == nil {
		return nil
	}
	return &exprInfo{b.Body.Attributes["condition"].Expr, src}
}

// flat emits one spec of category cat per changed argument and per changed
// nested block group of two bodies, either of which may be missing.
func (d *decomposer) flat(bi, hi *item, bb, hb *hclsyntax.Body, cat, prefix string) {
	names := map[string]bool{}
	for _, b := range []*hclsyntax.Body{bb, hb} {
		if b != nil {
			for n := range b.Attributes {
				names[n] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		var bx, hx *exprInfo
		if bb != nil && bb.Attributes[name] != nil {
			bx = &exprInfo{bb.Attributes[name].Expr, bi.src}
		}
		if hb != nil && hb.Attributes[name] != nil {
			hx = &exprInfo{hb.Attributes[name].Expr, hi.src}
		}
		if bx != nil && hx != nil && bx.key() == hx.key() {
			continue
		}
		s := d.at(bi, hi, bb, hb, name, bx, hx)
		s.cat, s.attr = cat, prefix+"."+name
		d.add(s)
	}
	bg, hg := groups(bb), groups(hb)
	keys := map[string]bool{}
	for k := range bg {
		keys[k] = true
	}
	for k := range hg {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		first, kind, same := firstDiff(bi.src, hi.src, bg[k], hg[k])
		if same {
			continue
		}
		s := spec{addr: hi.addr, attr: prefix + "." + k, kind: kind, cat: cat}
		if first.head != nil {
			s.file, s.line = hi.file, first.head.TypeRange.Start.Line
		} else {
			s.file, s.line = bi.file, first.base.TypeRange.Start.Line
		}
		d.add(s)
	}
}
