package behaviour

import (
	"path"
	"regexp"
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/modulestf/facts/internal/facts"
	"github.com/zclconf/go-cty/cty"
)

// awsSource is the one provider the curated value sweeps were measured with.
const awsSource = "registry.terraform.io/hashicorp/aws"

// curatedSweeps are the arguments, with their type, that a value sweep may
// add to a prior state without them, by resource type. Whether an argument
// updates or replaces its resource is not in the provider schema, so each is
// measured with the pinned provider before it is listed. A type here must be
// a curated fixture type too, which a test in internal/fixture holds.
var curatedSweeps = map[string]map[string]string{
	"aws_iam_policy": {"tags": "map(string)"},
}

// ValueSweepType returns the type of an argument curated for a value sweep of
// the resource type, and false for any other.
func ValueSweepType(resource, attr string) (string, bool) {
	typ, ok := curatedSweeps[resource][attr]
	return typ, ok
}

// ValueSweep asks L3 for the plan of every value state of an added
// argument's type against a prior state without it. The argument's own
// expression is not evaluated: whatever it yields is a value of the type.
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
	for _, s := range specs {
		if out[s.sid] == "" && s.follows == nil && !c.sealedExample(path.Dir(s.file)) {
			return nil
		}
	}
	return out
}

// onlyAdds reports that the added argument is the whole change of its block,
// that the block does not steer its own plan by a lifecycle rule, that the
// value can be other than empty, and that nothing in the module reads it.
func (c *classifier) onlyAdds(s spec) bool {
	v := c.views[path.Dir(s.file)]
	if v[0] == nil || v[1] == nil || v[1].unwalked {
		return false
	}
	b, h := v[0].items["resource."+s.addr], v[1].items["resource."+s.addr]
	if b == nil || h == nil || withoutAttr(b.block.Body, "", b.src, true) != withoutAttr(h.block.Body, s.attr, h.src, true) {
		return false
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
	return !constantEmpty(s.h.expr) && !readsArgument(v[1], s.addr, s.attr)
}

// constantEmpty reports an expression that reads nothing and is null, holds
// no element that is set, or cannot be evaluated here: it may plan no change
// at all, so no value sweep stands for it.
func constantEmpty(e hclsyntax.Expression) bool {
	if len(e.Variables()) > 0 {
		return false
	}
	val, diags := e.Value(nil)
	if diags.HasErrors() || val.IsNull() || !val.IsWhollyKnown() {
		return true
	}
	if !val.CanIterateElements() {
		return false
	}
	for it := val.ElementIterator(); it.Next(); {
		if _, el := it.Element(); !el.IsNull() {
			return false
		}
	}
	return true
}

// attrAfter is the attribute read right after a resource address, past one
// index or splat. Its bracket holds no other bracket.
var attrAfter = regexp.MustCompile(`\A(?:\[[^\[\]]*\]|\.\*)?\.([A-Za-z_][A-Za-z0-9_-]*)`)

// readsArgument reports whether an expression of the module may read the
// argument attr of the resource addr, or its tags_all, which holds tags: it
// names one of them, or the resource as a whole. A depends_on of a managed
// resource only orders. One of a data source or module defers its reads while
// the resource has a pending change, so it counts.
func readsArgument(v *view, addr, attr string) bool {
	order := map[*hclsyntax.ScopeTraversalExpr]bool{}
	src := map[string][]byte{}
	for _, it := range v.items {
		src[it.file] = it.src
		if it.kind != itemResource || it.block.Body.Attributes["depends_on"] == nil {
			continue
		}
		_ = hclsyntax.VisitAll(it.block.Body.Attributes["depends_on"].Expr, func(n hclsyntax.Node) hcl.Diagnostics {
			if st, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
				order[st] = true
			}
			return nil
		})
	}
	found := false
	for _, f := range v.files {
		_ = hclsyntax.VisitAll(f.body, func(n hclsyntax.Node) hcl.Diagnostics {
			st, ok := n.(*hclsyntax.ScopeTraversalExpr)
			if !ok || order[st] {
				return nil
			}
			tr := facts.Unaliased(st.Traversal)
			if len(tr) < 2 || tr.RootName()+"."+attrName(tr[1]) != addr {
				return nil
			}
			// A file with no block has no source here; its reads count.
			var m [][]byte
			if data, end := src[f.path], tr[1].SourceRange().End.Byte; end <= len(data) {
				m = attrAfter.FindSubmatch(data[end:])
			}
			if m == nil || string(m[1]) == attr || string(m[1]) == attr+"_all" {
				found = true
			}
			return nil
		})
	}
	return found
}

// decideValueSweep returns why the L3 runs of a value sweep do not show that
// the added argument only updates its resource in place, or "" when they do:
// every required case observed at both revisions, no action planned at the
// base, where the argument is null, and at the head an update, or no action
// for a value the provider keeps equal to the prior one, with one update at
// least.
func decideValueSweep(t Trigger, l *Ladder) string {
	if len(t.ValueSweep.Cases) == 0 {
		return "the value sweep lists no case"
	}
	pairs, why := levelPairs(t.ID, LevelL3, l, t.ValueSweep.Cases)
	if why != "" {
		return why
	}
	updates := 0
	for _, p := range pairs {
		same := func(o Observation) bool {
			return deref(o.Action) == "no-op" && o.UnchangedVsPrior != nil && *o.UnchangedVsPrior
		}
		switch {
		case failed(p.base) || failed(p.head):
			return "L3 case \"" + p.id + "\" has no plan"
		case !same(p.base) || !jsonEqual(p.base.Value, []byte("null")):
			return "L3 case \"" + p.id + "\" plans a change with no argument"
		case deref(p.head.Action) == "update":
			updates++
		case !same(p.head):
			return "L3 case \"" + p.id + "\" plans neither an update nor the prior value"
		}
	}
	if updates == 0 {
		return "no L3 case plans an update"
	}
	return ""
}

// evalSweptClaim decides a claim on a value sweep trigger. The sweep plans
// values, not the argument's expression, so it decides a planned action
// alone: update holds when every value that changes anything updates, and
// no-op depends on the value.
func evalSweptClaim(c Claim, t Trigger, l *Ladder) (string, string) {
	if c.PredicateType != PredPlanAction {
		return StateUnverifiable, "L3 plans the values of the argument's type, not its expression, which decides only a planned action"
	}
	head := c.Revision == "head"
	if head && c.Action == "no-op" {
		return StateUnverifiable, "whether the argument plans no change depends on its value"
	}
	support := 0
	for _, r := range validRuns(l, t.ID, []string{LevelL3}) {
		if r.Observations == nil {
			continue
		}
		obs := r.Observations.Base
		if head {
			obs = r.Observations.Head
		}
		for _, o := range obs {
			if head && c.Action == "update" && deref(o.Action) == "no-op" {
				continue // the value is no change, such as an empty map
			}
			switch judge(c, o) {
			case vContradict:
				return StateRefuted, "L3 " + c.Revision + " case \"" + o.Case + "\" contradicts it"
			case vSupport:
				support++
			}
		}
	}
	if why := decideValueSweep(t, l); why != "" {
		return StateUnverifiable, why
	}
	if support == 0 {
		return StateUnverifiable, "no observation is about the claim"
	}
	return StateVerified, "every value of the argument's type that changes the resource plans it"
}

// validValueSweep reports a trigger whose value sweep a report may carry:
// one that selects L3, with cases over the one input "value".
func validValueSweep(t Trigger) bool {
	return t.ValueSweep == nil || slices.Contains(t.Levels, LevelL3) && t.BaseAbsent && parseType(t.ValueSweep.Type) != cty.DynamicPseudoType &&
		!slices.ContainsFunc(t.ValueSweep.Cases, func(c Case) bool { _, ok := c.Inputs["value"]; return !ok || len(c.Inputs) != 1 })
}
