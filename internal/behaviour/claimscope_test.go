package behaviour

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// scopeObs is an L3 observation of a case whose inputs a and b are in the
// named scope states.
func scopeObs(id, a, b string, set func(*Observation)) Observation {
	states := map[string]CaseInput{
		"wholly_unknown": {Unknown: true}, "empty": {Value: raw([]any{})}, "single": {Value: raw([]any{"x"})}, "null": {Null: true},
	}
	o := Observation{Case: id, Known: new(true), Inputs: map[string]json.RawMessage{"a": raw(states[a]), "b": raw(states[b])}}
	set(&o)
	return o
}

func plansUnknown(o *Observation) {
	o.Known, o.Action, o.UnknownMask = new(false), new("update"), raw(true)
}

func plansUnchanged(o *Observation) {
	o.Value, o.Action, o.UnchangedVsPrior = raw([]any{"x"}), new("no-op"), new(true)
}

func plansNothing(o *Observation) { o.Known, o.Error = new(false), new(true) }

func plansSensitive(o *Observation) { plansUnchanged(o); o.Sensitive = true }

// scopeLadder is one L3 run of T-001 with these head observations.
func scopeLadder(head ...Observation) *Ladder {
	control, fixture := "valid", strings.Repeat("a", 64)
	return &Ladder{Runs: []LadderRun{{TriggerID: "T-001", Level: LevelL3, State: "ran", Control: &control, FixtureSHA256: &fixture,
		Observations: &Observations{Head: head}}}}
}

// The head of ids = length(var.b) > 0 ? var.b : var.a plans the attribute
// unknown only for an empty b beside an unknown a.
func TestPlanClaimScope(t *testing.T) {
	t.Parallel()
	empty, single := scopeObs("empty", "wholly_unknown", "empty", plansUnknown), scopeObs("single", "wholly_unknown", "single", plansUnchanged)
	failed := scopeObs("failed", "wholly_unknown", "null", plansNothing)
	hidden := scopeObs("hidden", "wholly_unknown", "null", plansSensitive)
	bEmpty, bSingle := map[string]string{"b": "empty"}, map[string]string{"b": "single"}
	for name, tc := range map[string]struct {
		pred, action string
		scope        map[string]string
		head         []Observation
		state        string
		outside      []string
		reason       string // a part of it
	}{
		"unknown, no scope":                       {PredPlanUnknown, "", nil, []Observation{empty, single}, StateRefuted, nil, `L3 head case "single" contradicts it`},
		"unknown, in its case":                    {PredPlanUnknown, "", bEmpty, []Observation{empty, single}, StateVerified, []string{"L3|single"}, "only in the cases it names (b empty)"},
		"action, no scope":                        {PredPlanAction, "update", nil, []Observation{empty, single}, StateRefuted, nil, "contradicts it"},
		"action, in its case":                     {PredPlanAction, "update", bEmpty, []Observation{empty, single}, StateVerified, []string{"L3|single"}, "L3|single"},
		"unchanged, no scope":                     {PredPlanUnchanged, "", nil, []Observation{empty, single}, StateUnverifiable, nil, "are unknown"},
		"unchanged, in its case":                  {PredPlanUnchanged, "", bSingle, []Observation{empty, single}, StateVerified, []string{"L3|empty"}, "L3|empty"},
		"a false claim about its case":            {PredPlanUnknown, "", bSingle, []Observation{empty, single}, StateRefuted, nil, `L3 head case "single" contradicts it`},
		"a false action about its case":           {PredPlanAction, "update", bSingle, []Observation{empty, single}, StateRefuted, nil, "contradicts it"},
		"a scope no case is in":                   {PredPlanUnknown, "", bEmpty, []Observation{single}, StateUnverifiable, []string{"L3|single"}, "no head case is in its scope (b empty)"},
		"two inputs, one in another state":        {PredPlanUnknown, "", map[string]string{"a": "single", "b": "empty"}, []Observation{empty}, StateUnverifiable, nil, "(a single, b empty)"},
		"it holds everywhere":                     {PredPlanUnknown, "", bEmpty, []Observation{empty}, StateVerified, nil, "1 observations support it, only in the cases it names (b empty)"},
		"a failed plan outside":                   {PredPlanUnknown, "", bEmpty, []Observation{empty, failed}, StateVerified, []string{"L3|failed"}, "does not hold or is not shown in L3|failed"},
		"a sensitive value outside":               {PredPlanUnchanged, "", bSingle, []Observation{single, hidden}, StateVerified, []string{"L3|hidden"}, "L3|hidden"},
		"a failed plan in its scope":              {PredPlanUnknown, "", map[string]string{"a": "wholly_unknown"}, []Observation{empty, failed}, StateVerified, nil, "1 of the cases it names failed to plan"},
		"only a failed plan in its scope":         {PredPlanUnknown, "", map[string]string{"b": "null"}, []Observation{failed}, StateUnverifiable, nil, "every case in its scope (b null) failed to plan"},
		"a failed plan, no scope, as before":      {PredPlanUnknown, "", nil, []Observation{empty, failed}, StateVerified, nil, "1 observations support it"},
		"nothing planned, no scope, as before":    {PredPlanUnknown, "", nil, nil, StateUnverifiable, nil, "no observation is about the claim"},
		"only a failed plan, no scope, as before": {PredPlanUnknown, "", nil, []Observation{failed}, StateUnverifiable, nil, "no observation is about the claim"},
		"one case, no scope, as before":           {PredPlanUnknown, "", nil, []Observation{empty}, StateVerified, nil, "1 observations support it"},
	} {
		c := Claim{ClaimID: "C-1", PredicateType: tc.pred, Node: "T-001", Revision: "head", Action: tc.action, Scope: tc.scope}
		cs := evalClaim(c, scopeLadder(tc.head...))
		if cs.State != tc.state || !slices.Equal(cs.Outside, tc.outside) || !strings.Contains(cs.Reason, tc.reason) {
			t.Errorf("%s: %s %v (%s)", name, cs.State, cs.Outside, cs.Reason)
		}
		if tc.scope == nil && strings.Contains(cs.Reason, "names") {
			t.Errorf("%s: %s", name, cs.Reason)
		}
	}
}

// The reason names a few cases, outside every one, sorted.
func TestPlanClaimScopeManyOutside(t *testing.T) {
	t.Parallel()
	head := []Observation{scopeObs("in", "wholly_unknown", "empty", plansUnknown)}
	for _, id := range []string{"f", "e", "d", "c", "b", "a"} {
		head = append(head, scopeObs(id, "wholly_unknown", "single", plansUnchanged))
	}
	cs := evalClaim(Claim{PredicateType: PredPlanUnknown, Node: "T-001", Revision: "head", Scope: map[string]string{"b": "empty"}}, scopeLadder(head...))
	if !slices.Equal(cs.Outside, []string{"L3|a", "L3|b", "L3|c", "L3|d", "L3|e", "L3|f"}) || !strings.HasSuffix(cs.Reason, "in L3|a, L3|b, L3|c, L3|d and 2 more") {
		t.Errorf("%v (%s)", cs.Outside, cs.Reason)
	}
}

// A scoped plan claim explains the difference of a case in its scope and of
// no other, and never verifies the trigger.
func TestPlanClaimScopeExplains(t *testing.T) {
	t.Parallel()
	head := []Observation{scopeObs("empty", "wholly_unknown", "empty", plansUnknown), scopeObs("single", "wholly_unknown", "single", plansUnknown)}
	base := []Observation{scopeObs("empty", "wholly_unknown", "empty", plansUnchanged), scopeObs("single", "wholly_unknown", "single", plansUnchanged)}
	l := scopeLadder(head...)
	l.Runs[0].Observations.Base = base
	scope := map[string]string{"b": "empty"}
	claims := []Claim{
		{ClaimID: "C-1", PredicateType: PredPlanUnchanged, Node: "T-001", Revision: "base"},
		{ClaimID: "C-2", PredicateType: PredPlanUnknown, Node: "T-001", Revision: "head", Scope: scope},
		{ClaimID: "C-3", PredicateType: PredPlanAction, Node: "T-001", Revision: "base", Action: "no-op"},
		{ClaimID: "C-4", PredicateType: PredPlanAction, Node: "T-001", Revision: "head", Action: "update", Scope: scope},
	}
	tr := Trigger{ID: "T-001", File: "main.tf", Levels: []string{LevelL3}, BaseExpr: new("var.b"), HeadExpr: new("var.a")}
	r := Evaluate(&Report{Triggers: []Trigger{tr}}, l, claims, nil)
	if len(r.Triggers[0].Changes) == 0 || r.Triggers[0].State != StateUnverifiable {
		t.Fatalf("%+v", r.Triggers[0])
	}
	for _, c := range r.Triggers[0].Changes {
		if c.Explained != (c.Case == "empty") {
			t.Errorf("case %s %s explained %v by %v", c.Case, c.Attribute, c.Explained, c.ExplainedBy)
		}
	}
}
