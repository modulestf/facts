package behaviour

import (
	"slices"
	"strings"
	"testing"
)

// TestBlockEvidence: a plan that lists a block type covers a changed block
// only when that block alone can have made it.
func TestBlockEvidence(t *testing.T) {
	t.Parallel()
	dyn := func(typ, each, body string) string {
		return "  dynamic \"" + typ + "\" {\n    for_each = " + each + "\n    content {\n" + body + "    }\n  }\n"
	}
	static := func(id string) string { return "  rule {\n    id = \"" + id + "\"\n  }\n" }
	arg := func(v string) string { return "      id = " + v + "\n" }
	inner := func(each string) string {
		return "      dynamic \"filter\" {\n        for_each = " + each + "\n        content {}\n      }\n"
	}
	wrapped := func(each string) string { return "      and {\n" + inner(each) + "      }\n" }
	cases := []struct {
		name, base, head string
		attr             string
		want             string // the state with rule planned
		reason           string
	}{
		{"one dynamic block", dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("2")), "dynamic.rule", StateCovered, ""},
		{"a dynamic block of another type beside it", dyn("rule", "var.a", arg("1")) + dyn("other", "var.a", ""),
			dyn("rule", "var.a", arg("2")) + dyn("other", "var.a", ""), "dynamic.rule", StateCovered, ""},
		{"dynamic added beside a static block", static("a"), static("a") + dyn("rule", "var.a", arg("1")), "dynamic.rule", StateUnverifiable, reasonSharedBlock},
		{"dynamic changed beside a static block", static("a") + dyn("rule", "var.a", arg("1")), static("a") + dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonSharedBlock},
		{"dynamic changed beside another dynamic block", dyn("rule", "var.a", arg("1")) + dyn("rule", "var.b", ""),
			dyn("rule", "var.a", arg("2")) + dyn("rule", "var.b", ""), "dynamic.rule", StateUnverifiable, reasonSharedBlock},
		{"dynamic removed beside a static block", static("a") + dyn("rule", "var.a", arg("1")), static("a"), "dynamic.rule", StateUnverifiable, reasonSharedBlock},
		{"static removed beside a dynamic block", static("a") + dyn("rule", "var.a", ""), dyn("rule", "var.a", ""), "rule", StateUnverifiable, reasonSharedBlock},
		{"second static removed", static("a") + static("b"), static("a"), "rule", StateUnverifiable, reasonSharedBlock},
		// A static block is always made.
		{"static changed beside a dynamic block", static("a") + dyn("rule", "var.a", ""), static("b") + dyn("rule", "var.a", ""), "rule.id", StateCovered, ""},
		{"static added beside a dynamic block", dyn("rule", "var.a", ""), static("a") + dyn("rule", "var.a", ""), "rule", StateCovered, ""},

		{"two inner dynamic blocks changed", dyn("rule", "var.a", inner("var.a")+inner("var.b")), dyn("rule", "var.a", inner("var.b")+inner("var.a")),
			"dynamic.rule", StateUnverifiable, reasonInnerDynamic},
		{"an inner dynamic block and an outer argument changed", dyn("rule", "var.a", arg("1")+inner("var.a")), dyn("rule", "var.a", arg("2")+inner("var.b")),
			"dynamic.rule", StateUnverifiable, reasonInnerDynamic},
		{"one inner dynamic block changed", dyn("rule", "var.a", inner("var.a")), dyn("rule", "var.a", inner("var.b")),
			"dynamic.rule.dynamic.filter", StateUnverifiable, reasonInnerDynamic},
		{"an inner dynamic block changed in a static block of the content", dyn("rule", "var.a", wrapped("var.a")), dyn("rule", "var.a", wrapped("var.b")),
			"dynamic.rule.and.dynamic.filter", StateUnverifiable, reasonInnerDynamic},
		{"an inner dynamic block moved into a static block", dyn("rule", "var.a", inner("var.a")), dyn("rule", "var.a", wrapped("var.a")),
			"dynamic.rule", StateUnverifiable, reasonInnerDynamic},
		{"an added dynamic block that holds one", "", dyn("rule", "var.a", inner("var.a")), "dynamic.rule", StateUnverifiable, reasonInnerDynamic},
		{"a static block that holds an added one", static("a"), "  rule {\n    id = \"a\"\n" + inner("var.a") + "  }\n",
			"rule.dynamic.filter", StateUnverifiable, reasonInnerDynamic},
		{"an added static block that holds one", "", "  rule {\n" + inner("var.a") + "  }\n", "rule", StateUnverifiable, reasonInnerDynamic},
		{"an outer argument beside an unchanged inner dynamic block", dyn("rule", "var.a", arg("1")+inner("var.a")), dyn("rule", "var.a", arg("2")+inner("var.a")),
			"dynamic.rule", StateCovered, ""},
	}
	vars := "variable \"a\" {\n  type = any\n}\nvariable \"b\" {\n  type = any\n}\n"
	cov := `{"class":"complete","examples":[{"dir":"examples/a","head":"planned","base":null,"addresses":["module.m.a_b.c"],
	  "attributes":{"module.m.a_b.c":["rule"]},"module_calls":{"m":"."}}]}`
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tree := func(body string) map[string]string {
				return map[string]string{"variables.tf": vars, "main.tf": "resource \"a_b\" \"c\" {\n" + body + "}\n"}
			}
			r := runPair(t, tree(c.base), tree(c.head), "")
			i := slices.IndexFunc(r.Triggers, func(tr Trigger) bool { return str(tr.Attribute) == c.attr && slices.Contains(tr.Levels, LevelL4) })
			if i < 0 {
				t.Fatalf("no L4 trigger at %s: %s", c.attr, mustJSON(t, r))
			}
			tr := r.Triggers[i]
			if got := deref(tr.Reason); got != c.reason {
				t.Errorf("reason %q, want %q", got, c.reason)
			}
			s := stateByID(evalWith(t, r, ladder(t, "", cov)), tr.ID)
			if s.State != c.want || c.reason != "" && !strings.Contains(s.Reason, c.reason) {
				t.Errorf("state %s (%s), want %s", s.State, s.Reason, c.want)
			}
		})
	}
}

// TestBlockEvidenceForEachOnly: L1 evaluates a for_each that alone changed,
// so the block that made the planned element does not matter.
func TestBlockEvidenceForEachOnly(t *testing.T) {
	t.Parallel()
	tree := func(each string) map[string]string {
		return map[string]string{"main.tf": "variable \"a\" {\n  type = list(string)\n}\nresource \"a_b\" \"c\" {\n  rule {}\n  dynamic \"rule\" {\n    for_each = " +
			each + "\n    content {}\n  }\n}\n"}
	}
	tr := find(t, runPair(t, tree("var.a"), tree("compact(var.a)"), ""), "main.tf", "a_b.c", "dynamic.rule")
	if !tr.ForEachOnly || !slices.Equal(tr.Levels, []string{LevelL1}) || strings.Contains(deref(tr.Reason), reasonSharedBlock) {
		t.Errorf("got %s", mustJSON(t, tr))
	}
}
