package behaviour

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/facts"
	"github.com/modulestf/facts/internal/hclnorm"
)

// awsSource is the one provider the curated value sweeps were measured with.
const awsSource = "registry.terraform.io/hashicorp/aws"

// sweepTarget is one argument a value sweep may add: its type, and the
// provider version its fixture was measured with.
type sweepTarget struct {
	typ, version string
}

// curatedSweeps are the arguments a value sweep may add to a prior state
// without them, by resource type. Whether an argument updates or replaces its
// resource is not in the provider schema, so each is measured with the pinned
// provider before it is listed. A type here must be a curated fixture type
// too, which a test in internal/fixture holds.
//
// Before a type is added, read its provider code as well: a required tag
// policy (validateRequiredTags) fails the plan of a type in the provider's
// tag policy lookup, which holds aws_iam_role but not aws_iam_policy.
var curatedSweeps = map[string]map[string]sweepTarget{
	"aws_iam_policy": {"tags": {typ: "map(string)", version: "6.70.0"}},
}

// ValueSweepType returns the type of an argument curated for a value sweep of
// the resource type, and false for any other.
func ValueSweepType(resource, attr string) (string, bool) {
	t, ok := curatedSweeps[resource][attr]
	return t.typ, ok
}

// ValueSweepTypes lists the resource types with a curated value sweep.
func ValueSweepTypes() []string { return slices.Sorted(maps.Keys(curatedSweeps)) }

// ValueSweep asks L3 for the plan of every value state of an added
// argument's type against a prior state without it. The argument's own
// expression is not evaluated: sweepable admits only forms that yield a value
// of the type for every caller.
type ValueSweep struct {
	// Type is the type constraint of the argument.
	Type string `json:"type"`
	// Cases are the required cases, each with the one input "value".
	Cases []Case `json:"cases"`
}

// newValueSweep is the sweep of an argument of type typ. A null is no case:
// it is the argument's base, which every case is compared with.
func newValueSweep(typ string) *ValueSweep {
	states := slices.DeleteFunc(varStates(parseType(typ), false, literalSet{}), func(st caseState) bool { return st.in.Null })
	cases, _ := sweepCases([]caseInput{{name: "value", states: states}}, true)
	return &ValueSweep{Type: typ, Cases: cases}
}

// valueSweeps returns the type of each spec, by sid, that L3 can decide by a
// value sweep: an argument the change adds to a managed resource of a curated
// target, where nothing else can reach the plan of that resource and nothing
// reads the argument.
func (c *classifier) valueSweeps(specs []spec) map[int]string {
	out := map[int]string{}
	for _, s := range specs {
		if s.kind != KindAdded || !s.baseAbsent || s.levels != nil || s.noLevels || s.res == nil || s.res.mode != itemResource ||
			s.res.source != awsSource || s.res.baseSource != awsSource || s.cat != CatUnclassified && s.cat != CatLiteral {
			continue
		}
		if typ, ok := ValueSweepType(s.res.typ, s.attr); ok && c.onlyAdds(s) {
			out[s.sid] = typ
		}
	}
	if len(out) == 0 {
		return nil
	}
	// Any other change may reach the resource through a reference, a file or
	// a caller, so its plan could then do more than the added argument does.
	// One in an example nothing else calls reaches that example's own blocks.
	shared := map[string]bool{}
	for _, s := range specs {
		if out[s.sid] != "" || s.follows != nil {
			continue
		}
		dir := path.Dir(s.file)
		if !c.sealedExample(dir) {
			return nil
		}
		shared[dir] = true
	}
	for _, s := range specs {
		if shared[path.Dir(s.file)] {
			delete(out, s.sid)
		}
	}
	return out
}

// onlyAdds reports that the added argument is the whole change of its block,
// that the block does not steer its own plan by a lifecycle rule, that its
// expression has a form whose value is known to be one of the type, and that nothing in the module reads it.
func (c *classifier) onlyAdds(s spec) bool {
	v := c.views[path.Dir(s.file)]
	if v[0] == nil || v[1] == nil || v[1].unwalked {
		return false
	}
	b, h := v[0].items["resource."+s.addr], v[1].items["resource."+s.addr]
	if b == nil || h == nil || withoutAttr(b.block.Body, "", b.src, true) != withoutAttr(h.block.Body, s.attr, h.src, true) {
		return false
	}
	if h.block.Body.Attributes[s.attr+"_all"] != nil {
		return false // it would set the attribute that follows the argument
	}
	for _, nb := range h.block.Body.Blocks {
		if nb.Type != "lifecycle" {
			continue
		}
		for name := range nb.Body.Attributes {
			if name != "create_before_destroy" && name != "prevent_destroy" {
				return false
			}
		}
		if len(nb.Body.Blocks) > 0 {
			return false
		}
	}
	return sweepable(v, b, h, s.h.expr) && !readsArgument(v[1], h, s.attr)
}

// sweepable reports an expression that yields a map(string), or the null of
// an unset argument, for every caller: exactly var.<name>, or a merge of such
// variables and of object literals with static keys whose values are strings
// (see instanceName). merge ignores a null argument. Any other form may fail
// or yield another type for some value, which no plan of the sweep shows.
func sweepable(v [2]*view, b, h *item, e hclsyntax.Expression) bool {
	if mapVar(v, e) {
		return true
	}
	fc, ok := e.(*hclsyntax.FunctionCallExpr)
	if !ok || fc.Name != "merge" || fc.ExpandFinal || len(fc.Args) == 0 {
		return false
	}
	sets := false
	for _, a := range fc.Args {
		if mapVar(v, a) {
			sets = true
			continue
		}
		o, ok := a.(*hclsyntax.ObjectConsExpr)
		if !ok {
			return false
		}
		for _, it := range o.Items {
			if _, static := staticKey(it.KeyExpr); !static || !instanceName(b, h, it.ValueExpr) {
				return false
			}
			sets = true
		}
	}
	return sets
}

// mapVar reports exactly var.<name> of a variable declared map(string) at
// both revisions that is neither ephemeral, which a resource argument
// refuses, nor sensitive.
func mapVar(v [2]*view, e hclsyntax.Expression) bool {
	st, ok := e.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(st.Traversal) != 2 || st.Traversal.RootName() != "var" || attrName(st.Traversal[1]) == "" {
		return false
	}
	for _, side := range v {
		it := side.items["variable."+attrName(st.Traversal[1])]
		if it == nil {
			return false
		}
		attrs := it.block.Body.Attributes
		if attrs["type"] == nil || (&exprInfo{attrs["type"].Expr, it.src}).key() != hclnorm.Key([]byte("map(string)"), false) {
			return false
		}
		for _, name := range []string{"ephemeral", "sensitive"} {
			if a := attrs[name]; a != nil && !literalBool(a.Expr, false) {
				return false
			}
		}
	}
	return true
}

// instanceName reports a quoted string whose parts are literals, each.key in
// a block with a for_each, or a reference that a plain string argument of the
// block already reads at the base: that argument, unchanged, needs the same
// instance and a value that is not null for every caller.
func instanceName(b, h *item, e hclsyntax.Expression) bool {
	parts, ok := nameParts(e)
	if !ok {
		return false
	}
	held := map[string]bool{}
	for _, a := range b.block.Body.Attributes {
		if ps, ok := nameParts(a.Expr); ok {
			for _, p := range ps {
				held[(&exprInfo{p, b.src}).key()] = true
			}
		}
	}
	for _, p := range parts {
		if lit, ok := p.(*hclsyntax.LiteralValueExpr); ok {
			if _, str := literalString(lit); !str {
				return false // the null of "${null}" is no string
			}
			continue
		}
		if key := (&exprInfo{p, h.src}).key(); key == hclnorm.Key([]byte("each.key"), false) && h.block.Body.Attributes["for_each"] != nil {
			continue
		} else if !held[key] || !resourceName.MatchString(strings.TrimSpace(string(p.Range().SliceBytes(h.src)))) {
			return false
		}
	}
	return true
}

// resourceName is the name of a managed resource, or of the instance of it
// that each.key or a number picks.
var resourceName = regexp.MustCompile(`\A[a-z][a-z0-9]*_[a-z0-9_]+\.[A-Za-z_][A-Za-z0-9_-]*(?:\[(?:each\.key|[0-9]+)\])?\.name\z`)

// nameParts are the parts of a quoted string: its literals and the
// expressions it interpolates. A heredoc is none.
func nameParts(e hclsyntax.Expression) ([]hclsyntax.Expression, bool) {
	switch x := e.(type) {
	case *hclsyntax.TemplateExpr:
		return x.Parts, true
	case *hclsyntax.TemplateWrapExpr:
		return []hclsyntax.Expression{x.Wrapped}, true
	}
	return nil, false
}

// readsArgument reports whether an expression of the module may read the
// argument attr of the resource h, or its <attr>_all. Every reference to the
// resource counts but res.x of a single instance, and res[<literal>].x,
// res[count.index].x or res[each.key].x of a counted one, with x another
// attribute: a splat, any other index or the whole resource can hand the
// argument on out of sight. A depends_on of a managed resource only orders.
// One of a data source or module defers its reads while the resource has a
// pending change, so it counts.
func readsArgument(v *view, h *item, attr string) bool {
	multi := h.block.Body.Attributes["count"] != nil || h.block.Body.Attributes["for_each"] != nil
	safe := map[*hclsyntax.ScopeTraversalExpr]bool{}
	for _, it := range v.items {
		if it.kind != itemResource || it.block.Body.Attributes["depends_on"] == nil {
			continue
		}
		_ = hclsyntax.VisitAll(it.block.Body.Attributes["depends_on"].Expr, func(n hclsyntax.Node) hcl.Diagnostics {
			if st, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
				safe[st] = true
			}
			return nil
		})
	}
	other := func(tr hcl.Traversal) bool {
		if len(tr) == 0 {
			return false
		}
		name := attrName(tr[0])
		return name != "" && name != attr && name != attr+"_all"
	}
	found := false
	for _, f := range v.files {
		// A parent is visited before its children.
		_ = hclsyntax.VisitAll(f.body, func(n hclsyntax.Node) hcl.Diagnostics {
			switch e := n.(type) {
			case *hclsyntax.RelativeTraversalExpr:
				ix, ok := e.Source.(*hclsyntax.IndexExpr)
				if !ok || !multi || !instanceKey(ix.Key) || !other(e.Traversal) {
					return nil
				}
				if st, ok := ix.Collection.(*hclsyntax.ScopeTraversalExpr); ok && len(facts.Unaliased(st.Traversal)) == 2 {
					safe[st] = true
				}
			case *hclsyntax.ScopeTraversalExpr:
				tr := facts.Unaliased(e.Traversal)
				if safe[e] || len(tr) < 2 || tr.RootName()+"."+attrName(tr[1]) != h.addr {
					return nil
				}
				rest := tr[2:]
				if multi && len(rest) > 0 {
					if _, ok := rest[0].(hcl.TraverseIndex); !ok {
						found = true // res.a may name an instance
						return nil
					}
					rest = rest[1:]
				}
				found = found || !other(rest)
			}
			return nil
		})
	}
	return found
}

// instanceKey reports exactly count.index or each.key.
func instanceKey(e hclsyntax.Expression) bool {
	st, ok := e.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(st.Traversal) != 2 {
		return false
	}
	name := st.Traversal.RootName() + "." + attrName(st.Traversal[1])
	return name == "count.index" || name == "each.key"
}

var sha256Pattern = regexp.MustCompile(`\A[0-9a-f]{64}\z`)

// valueSweepRun returns the one L3 run that can decide a value sweep, or why there
// is none: the record pins the version the target was measured with and no
// other version of the provider, the run names that fixture, and its
// observations are the engine's own cases, in order, at both revisions. A
// second run is refused: its evidence may come from another fixture.
func valueSweepRun(t Trigger, l *Ladder) (LadderRun, string) {
	typ, _, _ := strings.Cut(deref(t.Address), ".")
	target := curatedSweeps[typ][deref(t.Attribute)]
	pinned := 0
	for _, p := range l.Pins {
		if p.Source == awsSource {
			pinned++
			if p.Version != target.version {
				return LadderRun{}, "the record pins another provider version than the value sweep was measured with"
			}
		}
	}
	if pinned != 1 {
		return LadderRun{}, "the record does not pin the provider of the value sweep once"
	}
	var runs []LadderRun
	for _, r := range l.Runs {
		if r.TriggerID == t.ID && r.Level == LevelL3 {
			runs = append(runs, r)
		}
	}
	if len(runs) != 1 || len(validRuns(l, t.ID, []string{LevelL3})) != 1 || runs[0].Observations == nil {
		return LadderRun{}, "L3 has not one run with a valid control"
	}
	r := runs[0]
	var fx struct {
		Library string `json:"library"`
		Base    string `json:"base_tree_sha256"`
		Head    string `json:"head_tree_sha256"`
		Prior   string `json:"prior_sha256"`
		Control *struct {
			Case     string `json:"case"`
			Action   string `json:"action"`
			Baseline bool   `json:"baseline"`
		} `json:"control"`
	}
	if json.Unmarshal(r.Observations.Fixture, &fx) != nil || fx.Library != typ+"/aws-"+target.version {
		return LadderRun{}, "the L3 run names another fixture than the value sweep's"
	}
	if c := fx.Control; c == nil || c.Case != "control" || c.Action != "no-op" || !c.Baseline {
		return LadderRun{}, "the L3 run's control is not the one plan with no change that matches the baseline"
	}
	for _, h := range []string{fx.Base, fx.Head, fx.Prior} {
		if !sha256Pattern.MatchString(h) {
			return LadderRun{}, "the L3 run lacks a hash of its trees or prior state"
		}
	}
	if sum := sha256.Sum256([]byte("base:" + fx.Base + "\nhead:" + fx.Head + "\n")); hex.EncodeToString(sum[:]) != deref(r.FixtureSHA256) {
		return LadderRun{}, "the L3 run's fixture hash is not that of its trees"
	}
	for _, obs := range [][]Observation{r.Observations.Base, r.Observations.Head} {
		if !slices.EqualFunc(obs, t.ValueSweep.Cases, func(o Observation, c Case) bool {
			return o.Case == c.ID && caseInputsMatch(o.Inputs, c.Inputs)
		}) {
			return LadderRun{}, "the L3 run does not observe the value sweep's cases in order"
		}
	}
	return r, ""
}

// decideValueSweep returns why the runs of a value sweep do not show that the
// added argument only updates its resource in place, or "" when they do: no
// run of the trigger at any level plans another action at the head, and in
// the one L3 run every case shows, by its own value, what it must.
func decideValueSweep(t Trigger, l *Ladder) string {
	if !validValueSweep(t) {
		return "the value sweep is not the one the engine builds"
	}
	for _, r := range validRuns(l, t.ID, []string{LevelL3, LevelL4}) {
		if r.Observations == nil {
			continue
		}
		for _, o := range r.Observations.Head {
			if o.Action != nil && *o.Action != "update" && *o.Action != "no-op" {
				return r.Level + " case \"" + o.Case + "\" plans " + *o.Action
			}
		}
	}
	r, why := valueSweepRun(t, l)
	if why != "" {
		return why
	}
	for i, c := range t.ValueSweep.Cases {
		in := c.Inputs["value"]
		if !shows(r.Observations.Base[i], in, unsetShape) {
			return "L3 case \"" + c.ID + "\" plans a change with no argument"
		}
		if !shows(r.Observations.Head[i], in, shapeOf(in)) {
			return "L3 case \"" + c.ID + "\" does not show the plan of its value"
		}
	}
	return ""
}

// sweepShape is the one observation accepted for a case.
type sweepShape struct {
	known  bool // else wholly unknown, with no value
	value  json.RawMessage
	length int64 // -1 for no length
	action string
}

// unsetShape is the plan of no argument: nothing to do, the null kept.
var unsetShape = sweepShape{known: true, value: json.RawMessage("null"), length: -1, action: "no-op"}

// shapeOf is the plan a value of the sweep must have at the head, as the
// pinned provider makes it: an unknown value, or a map with an unknown
// element, updates to a wholly unknown one; a map with an element set updates
// to exactly that map; a map with none is the null of no argument.
func shapeOf(in CaseInput) sweepShape {
	if in.Unknown || len(in.UnknownElements) > 0 {
		return sweepShape{length: -1, action: "update"}
	}
	var els map[string]json.RawMessage
	if json.Unmarshal(in.Value, &els) != nil {
		return sweepShape{} // no observation has its empty action
	}
	for _, v := range els {
		if !jsonEqual(v, []byte("null")) {
			return sweepShape{known: true, value: in.Value, length: int64(len(els)), action: "update"}
		}
	}
	return unsetShape
}

// shows reports an observation of exactly the shape want for the case input
// in, every field that says whether the value is known agreeing.
func shows(o Observation, in CaseInput, want sweepShape) bool {
	if failed(o) || o.Sensitive || o.Redacted || o.Known == nil || o.WhollyUnknown == nil || o.UnknownMask == nil || o.Action == nil {
		return false
	}
	var inputs []string
	if in.Unknown || len(in.UnknownElements) > 0 {
		inputs = []string{"value"}
	}
	mask := "true"
	if want.known {
		mask = "false"
	}
	if *o.Known != want.known || *o.WhollyUnknown == want.known || !jsonEqual(o.UnknownMask, []byte(mask)) ||
		*o.Action != want.action || !slices.Equal(o.UnknownInputs, inputs) {
		return false
	}
	if (o.Length != nil) != (want.length >= 0) || o.Length != nil && *o.Length != want.length {
		return false
	}
	if !want.known {
		return o.Value == nil && o.UnchangedVsPrior == nil
	}
	return o.Value != nil && jsonEqual(o.Value, want.value) && sameBool(o.UnchangedVsPrior, new(want.action == "no-op"))
}

// evalSweptClaim decides a claim on a value sweep trigger. A contradiction in
// any run of a level the trigger selects refutes it. The sweep plans values,
// not the argument's expression, so it verifies a planned action alone:
// update holds when every value that changes anything updates, and no-op at
// the head depends on the value.
func evalSweptClaim(c Claim, t Trigger, l *Ladder) (string, string) {
	if c.PredicateType != PredPlanAction {
		plans := *l
		plans.Runs = validRuns(l, t.ID, []string{LevelL4})
		if state, why := evalClaim(c, t.Levels, &plans); state == StateRefuted {
			return state, why
		}
		return StateUnverifiable, "L3 plans the values of the argument's type, not its expression, which decides only a planned action"
	}
	head := c.Revision == "head"
	support := 0
	for _, r := range validRuns(l, t.ID, []string{LevelL3, LevelL4}) {
		if r.Observations == nil {
			continue
		}
		obs := r.Observations.Base
		if head {
			obs = r.Observations.Head
		}
		for _, o := range obs {
			// A value of the sweep that is no change, such as an empty map, says
			// nothing of update, and one that is says nothing of no-op.
			if r.Level == LevelL3 && head && (c.Action == "update" && deref(o.Action) == "no-op" || c.Action == "no-op" && deref(o.Action) == "update") {
				continue
			}
			switch judge(c, o) {
			case vContradict:
				return StateRefuted, r.Level + " " + c.Revision + " case \"" + o.Case + "\" contradicts it"
			case vSupport:
				support++
			}
		}
	}
	if head && c.Action == "no-op" {
		return StateUnverifiable, "whether the argument plans no change depends on its value"
	}
	if why := decideValueSweep(t, l); why != "" {
		return StateUnverifiable, why
	}
	if support == 0 {
		return StateUnverifiable, "no observation is about the claim"
	}
	return StateVerified, "every value of the argument's type that changes the resource plans it"
}

// validValueSweep reports a trigger with no value sweep, or with exactly the
// one the engine builds for a curated target.
func validValueSweep(t Trigger) bool {
	if t.ValueSweep == nil {
		return true
	}
	typ, name, _ := strings.Cut(deref(t.Address), ".")
	target, ok := ValueSweepType(typ, deref(t.Attribute))
	if !ok || name == "" || strings.Contains(name, ".") || t.ChangeKind != KindAdded || !t.BaseAbsent || deref(t.BaseExpr) != "null" ||
		!slices.Equal(t.Levels, []string{LevelL3, LevelL4}) || t.ValueSweep.Type != target {
		return false
	}
	got, err1 := json.Marshal(t.ValueSweep.Cases)
	want, err2 := json.Marshal(newValueSweep(target).Cases)
	return err1 == nil && err2 == nil && jsonEqual(got, want)
}
