package behaviour

import "testing"

// An output the change adds to an example is covered by that example's own
// plan; any other output, change, example or plan class is not.
func TestExampleOutputCovered(t *testing.T) {
	t.Parallel()
	const call = "module \"q\" {\n  source = \"../..\"\n}\n"
	const out = "output \"arn\" {\n  value = module.q.arn\n}\n"
	in := func(dir, body string) map[string]string {
		return map[string]string{"variables.tf": "", dir + "/main.tf": body}
	}
	const ex = "examples/complete"
	for name, tc := range map[string]struct {
		base, head map[string]string
		dir, class string
		claims     []ClaimState
		want       string
	}{
		"planned":                       {in(ex, call), in(ex, call+out), ex, "planned", nil, StateCovered},
		"planned, no changes":           {in(ex, call), in(ex, call+out), ex, "planned-no-changes", nil, StateCovered},
		"plan failed":                   {in(ex, call), in(ex, call+out), ex, "code-error", nil, StateUnverifiable},
		"another example":               {in(ex, call), in(ex, call+out), "examples/basic", "planned", nil, StateUnverifiable},
		"an output changed":             {in(ex, call+"output \"arn\" {\n  value = module.q.id\n}\n"), in(ex, call+out), ex, "planned", nil, StateUnverifiable},
		"an output removed":             {in(ex, call+out), in(ex, call), ex, "planned", nil, StateUnverifiable},
		"an argument added":             {in(ex, call+out), in(ex, call+"output \"arn\" {\n  value     = module.q.arn\n  sensitive = true\n}\n"), ex, "planned", nil, StateUnverifiable},
		"a module argument named value": {in(ex, call), in(ex, "module \"q\" {\n  source = \"../..\"\n  value  = path.root\n}\n"), ex, "planned", nil, StateUnverifiable},
		"a local added":                 {in(ex, call), in(ex, call+"locals {\n  a = module.q.arn\n}\n"), ex, "planned", nil, StateUnverifiable},
		"an output of a module":         {in("modules/m", call), in("modules/m", call+out), ex, "planned", nil, StateUnverifiable},
		"an unverified claim":           {in(ex, call), in(ex, call+out), ex, "planned", []ClaimState{{ClaimID: "C-1", State: StateUnverifiable}}, StateUnverifiable},
		"a verified claim":              {in(ex, call), in(ex, call+out), ex, "planned", []ClaimState{{ClaimID: "C-1", State: StateVerified}}, StateCovered},
		"a refuted claim":               {in(ex, call), in(ex, call+out), ex, "planned", []ClaimState{{ClaimID: "C-1", State: StateRefuted}}, StateRefuted},
	} {
		tr := onlyTrigger(t, runPair(t, tc.base, tc.head, ""))
		l := &Ladder{Coverage: Coverage{Class: "complete", Examples: []CoverageExample{{Dir: tc.dir, Head: tc.class}}}}
		if ts := evalTrigger(tr, l, tc.claims, nil, nil, false); ts.State != tc.want {
			t.Errorf("%s: %s (%s), want %s", name, ts.State, ts.Reason, tc.want)
		}
	}
	// A resource added to a planned example is not covered by this rule.
	tr := onlyTrigger(t, runPair(t, in(ex, call), in(ex, call+"resource \"a_b\" \"c\" {}\n"), ""))
	l := &Ladder{Coverage: Coverage{Class: "complete", Examples: []CoverageExample{{Dir: ex, Head: "planned"}}}}
	if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.State != StateUnverifiable {
		t.Errorf("a resource: %s", ts.State)
	}
}
