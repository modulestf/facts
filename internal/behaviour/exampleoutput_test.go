package behaviour

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/facts"
)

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
		"a module argument named value": {in(ex, call), in(ex, "module \"q\" {\n  source = \"../..\"\n  value  = var.v\n}\n"), ex, "planned", nil, StateUnverifiable},
		"a literal output changed":      {in(ex, "output \"a\" {\n  value = 1\n}\n"), in(ex, "output \"a\" {\n  value = 2\n}\n"), ex, "planned", nil, StateUnverifiable},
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
	// An example that something else may call is not sealed: the output stays
	// at L1.
	for name, extra := range map[string]map[string]string{
		"the root calls it":           {"main.tf": "module \"ex\" {\n  source = \"./examples/complete\"\n}\n"},
		"a sibling calls it":          {"examples/b/main.tf": "module \"ex\" {\n  source = \"../Complete\"\n}\n"},
		"a test calls it":             {"tests/a.tftest.hcl": "run \"a\" {\n  module {\n    source = \"./examples/complete\"\n  }\n}\n"},
		"an escape may":               {"main.tf": "locals {\n  a = \"\\u002f\"\n}\n"},
		"a long escape may":           {"main.tf": "locals {\n  a = \"\\U00000063\"\n}\n"},
		"a large file may":            {"big.tf": "# " + strings.Repeat("x", 3<<20) + "\n"},
		"the root reads its files":    {"main.tf": "output \"f\" {\n  value = fileset(\"${path.module}/examples\", \"**\")\n}\n"},
		"a nested directory calls it": {ex + "/sub/main.tf": "module \"p\" {\n  source = \"../\"\n}\n"},
		"a wildcard may":              {"main.tf": "output \"f\" {\n  value = fileset(\"${path.module}/examples/*\", \"*.tf\")\n}\n"},
		"a string names a file":       {"main.tf": "output \"f\" {\n  value = \"examples\"\n}\n"},
		"a read may climb":            {"main.tf": "variable \"f\" {}\noutput \"f\" {\n  value = file(\"${path.module}/x/${var.f}\")\n}\n"},
		"a json file is there":        {"x.tf.json": "{}"},
		"a link is there":             {"link": "->examples/complete"},
	} {
		b, h := in(ex, call), in(ex, call+out)
		for p, body := range extra {
			b[p], h[p] = body, body
		}
		// The output is the last trigger: the file's bytes may have one too.
		if tr := lastTrigger(runPairLinks(t, b, h)); len(tr.Levels) != 1 || tr.Levels[0] != LevelL1 {
			t.Errorf("%s: levels %v", name, tr.Levels)
		}
	}
	// A file renamed into the example may have been read at its old path.
	b, h := in(ex, call), in(ex, call)
	b["payload.txt"], h[ex+"/outputs.tf"] = out, out
	for _, tr := range runPair(t, b, h, "").Triggers {
		if str(tr.Address) == "output.arn" && tr.Levels[0] != LevelL1 {
			t.Errorf("renamed: levels %v", tr.Levels)
		}
	}
	// Its own files and files no tool loads may hold the name.
	b, h = in(ex, call+"# complete\n"), in(ex, call+"# complete\n"+out)
	b["README.md"], h["README.md"] = "complete", "complete"
	if tr := onlyTrigger(t, runPair(t, b, h, "")); len(tr.Levels) != 1 || tr.Levels[0] != LevelL4 {
		t.Errorf("sealed: levels %v", tr.Levels)
	}
	// A removed output, and one of a submodule, keep L1.
	for _, p := range [][2]map[string]string{{in(ex, call+out), in(ex, call)}, {in("modules/m", call), in("modules/m", call+out)}} {
		if tr := onlyTrigger(t, runPair(t, p[0], p[1], "")); len(tr.Levels) != 1 || tr.Levels[0] != LevelL1 {
			t.Errorf("%s %s: levels %v", tr.File, tr.ChangeKind, tr.Levels)
		}
	}
	// A resource added to a planned example is not covered by this rule.
	tr := onlyTrigger(t, runPair(t, in(ex, call), in(ex, call+"resource \"a_b\" \"c\" {}\n"), ""))
	l := &Ladder{Coverage: Coverage{Class: "complete", Examples: []CoverageExample{{Dir: ex, Head: "planned"}}}}
	if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.State != StateUnverifiable {
		t.Errorf("a resource: %s", ts.State)
	}
}

// runPairLinks is runPair with a body "->target" written as a link.
func runPairLinks(t *testing.T, base, head map[string]string) *Report {
	t.Helper()
	write := func(files map[string]string) string {
		plain, links := map[string]string{}, map[string]string{}
		for p, body := range files {
			if to, ok := strings.CutPrefix(body, "->"); ok {
				links[p] = to
			} else {
				plain[p] = body
			}
		}
		root := writeTree(t, plain)
		for p, to := range links {
			if err := os.Symlink(to, filepath.Join(root, p)); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	r, err := Run(Options{Head: write(head), Base: write(base), Limits: facts.DefaultLimits})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lastTrigger(r *Report) Trigger { return r.Triggers[len(r.Triggers)-1] }
