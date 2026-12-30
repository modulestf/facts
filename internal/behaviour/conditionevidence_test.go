package behaviour

import (
	"fmt"
	"strings"
	"testing"
)

// The example can pass var.a = "other", while var.a = "new" starts
// failing the same condition when the literal changes.
func TestConditionEvidence(t *testing.T) {
	t.Parallel()
	condition := func(kind, read string) string {
		return fmt.Sprintf("%s {\n  condition = %s != var.a\n  error_message = \"conflict\"\n}\n", kind, read)
	}
	check := func(read string) string {
		return "check \"ok\" {\n" + condition("assert", read) + "}\n"
	}
	post := func(read string) string {
		return "lifecycle {\n" + condition("postcondition", read) + "}\n"
	}
	const (
		direct = "a_b.c.n"
		chain  = "locals { value = a_b.c.n }\nlocals { next = upper(local.value) }\n"
	)
	for _, c := range []struct {
		name, body, extra string
		want              string
	}{
		{"self", post("self.n"), "", StateUnverifiable},
		{"other self attribute", post("self.keep"), "", StateCovered},
		{"another self", "", "resource \"a_b\" \"d\" {\n" + post("self.n") + "}\n", StateCovered},
		{"precondition", "", "resource \"a_b\" \"d\" {\nlifecycle {\n" + condition("precondition", direct) + "}\n}\n", StateUnverifiable},
		{"output", "", "output \"o\" {\nvalue = 1\n" + condition("precondition", direct) + "}\n", StateUnverifiable},
		{"check", "", check(direct), StateUnverifiable},
		{"validation", "", "variable \"token\" {\n" + condition("validation", "coalesce(var.token, "+direct+")") + "}\n", StateUnverifiable},
		{"through another resource", "", "resource \"a_b\" \"d\" { n = a_b.c.n }\n" + check("a_b.d.n"), StateUnverifiable},
		{"through an indexed resource", "", "resource \"a_b\" \"d\" {\ncount = 1\nn = a_b.c.n\n}\n" + check("a_b.d[0].n"), StateUnverifiable},
		{"through a computed result", "", "data \"a_b\" \"d\" { input = a_b.c.n }\n" + check("data.a_b.d.result"), StateUnverifiable},
		{"through a block", "", "data \"a_b\" \"d\" {\nrule { id = a_b.c.n }\n}\n" + check("data.a_b.d.result"), StateUnverifiable},
		{"other resource", "", "resource \"a_b\" \"d\" { n = var.b }\n" + check("a_b.d.n"), StateCovered},
		{"other data source", "", "data \"a_b\" \"c\" { n = var.b }\n" + check("data.a_b.c.n"), StateCovered},
		{"data postcondition", "", "data \"a_b\" \"d\" {\nlifecycle {\n" + condition("postcondition", direct) + "}\n}\n", StateUnverifiable},
		{"data self", "", "data \"a_b\" \"d\" {\nn = var.b\n" + post("self.n") + "}\n", StateCovered},
		{"qualified resource", "", check("resource.a_b.c.n"), StateUnverifiable},
		{"qualified unrelated field", "", check("resource.a_b.c.keep"), StateCovered},
		{"whole reference", "", check("jsonencode(a_b.c)"), StateUnverifiable},
		{"indirect attribute", "", check("a_b.c[var.b]"), StateUnverifiable},
		{"instance", "count = 1\n", check("a_b.c[0].n"), StateUnverifiable},
		{"splat", "count = 1\n", check("join(\",\", a_b.c[*].n)"), StateUnverifiable},
		{"locals", "", chain + check("local.next"), StateUnverifiable},
		{"unused local", "", chain + check("var.b"), StateCovered},
		{"shared local", "", "locals { x = var.b }\n" + check("coalesce(local.x, local.x)"), StateCovered},
		{"local of another attribute", "", "locals { other = a_b.c.keep }\n" + check("local.other"), StateCovered},
		{"missing local", "", check("local.missing"), StateUnverifiable},
		{"cycle", "", "locals { x = local.y }\nlocals { y = local.x }\n" + check("local.y"), StateUnverifiable},
		{"whole local", "", "locals { obj = a_b.c }\n" + check("local.obj[var.b]"), StateUnverifiable},
		{"unresolved module output", "", check("module.other.result"), StateUnverifiable},
		{"message only", "", strings.Replace(check("var.b"), "conflict", "${a_b.c.n}", 1), StateCovered},
		{"provider condition block", "", "resource \"a_b\" \"d\" {\nassert { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider validation", "", "resource \"a_b\" \"d\" {\nvalidation { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider precondition", "", "resource \"a_b\" \"d\" {\nprecondition { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider nested precondition", "", "resource \"a_b\" \"d\" {\nrule {\nprecondition { condition = a_b.c.n }\n}\n}\n", StateCovered},
		{"check data argument", "", "check \"ok\" {\ndata \"a_b\" \"d\" { condition = a_b.c.n }\n" + condition("assert", "var.b") + "}\n", StateCovered},
		{"ordinary argument", "", "resource \"a_b\" \"d\" { condition = a_b.c.n }\n", StateCovered},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := func(id string) map[string]string {
				return map[string]string{"main.tf": evidenceVars + "resource \"a_b\" \"c\" {\n  n = \"" + id + "\"\n  keep = \"other\"\n" + c.body + "}\n", "conditions.tf": c.extra}
			}
			checkConditionEvidence(t, tree("old"), tree("new"), "a_b.c", "n", c.want)
		})
	}
}

// An unresolved condition prevents plan coverage, but has no bearing on
// the expression sweep or the evidence for a whole new resource.
func TestConditionLevels(t *testing.T) {
	t.Parallel()
	tree := func(fn, each, extra string) map[string]string {
		return map[string]string{"main.tf": evidenceVars + fmt.Sprintf(`check "ok" {
  assert {
    condition = module.other.result != var.a
    error_message = "no"
  }
}
resource "a_b" "c" {
  n = %s(var.b)
  dynamic "rule" {
    for_each = %s
    content { id = 1 }
  }
}
%s
`, fn, each, extra)}
	}
	r := runPair(t, tree("lower", "[1]", ""), tree("upper", "[2]", `resource "a_b" "d" { n = 1 }`), "")
	if len(r.Triggers) < 3 {
		t.Fatal("expected a wrapper, for_each and new resource")
	}
	for _, tr := range r.Triggers {
		if strings.Contains(deref(tr.Reason), reasonCondition) {
			t.Errorf("condition affected %s", tr.ID)
		}
	}
}

func checkConditionEvidence(t *testing.T, base, head map[string]string, addr, attr, want string) {
	t.Helper()
	r := runPair(t, base, head, "")
	tr := find(t, r, "main.tf", addr, attr)
	cov := strings.Replace(evidenceCoverage, `"attributes":{`, `"attributes":{"module.m.data.a_b.c":["n"],`, 1)
	got := stateByID(evalWith(t, r, ladder(t, "", cov)), tr.ID)
	if got.State != want || (want == StateUnverifiable && !strings.Contains(got.Reason, reasonCondition)) {
		t.Errorf("got %s (%s), want %s", got.State, got.Reason, want)
	}
}

func TestConditionScope(t *testing.T) {
	t.Parallel()
	const check = "check \"ok\" {\n  assert {\n    condition = %s != var.a\n    error_message = \"no\"\n  }\n}\n"
	for _, c := range []struct{ name, block, read, addr, attr string }{
		{"data", "data \"a_b\" \"c\" { n = %d }", "data.a_b.c.n", "data.a_b.c", "n"},
		{"static", "resource \"a_b\" \"c\" {\n  rule { id = %d }\n}", "a_b.c.rule[0].id", "a_b.c", "rule.id"},
		{"dynamic", "resource \"a_b\" \"c\" {\n dynamic \"rule\" {\n  for_each = [1]\n  content { id = %d }\n }\n}", "a_b.c.rule[0].id", "a_b.c", "dynamic.rule"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := func(id int) map[string]string {
				return map[string]string{"main.tf": evidenceVars + fmt.Sprintf(c.block, id) + "\n" + fmt.Sprintf(check, c.read)}
			}
			checkConditionEvidence(t, tree(1), tree(2), c.addr, c.attr, StateUnverifiable)
		})
	}
	tree := func(n int, locals, read string) map[string]string {
		return map[string]string{
			"main.tf":                evidenceVars + fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\n", n) + locals + fmt.Sprintf(check, read),
			"tests/smoke.tftest.hcl": "run \"test\" {\n  assert {\n    condition = a_b.c.n != 2\n    error_message = \"no\"\n  }\n}\n",
			"modules/other/main.tf":  fmt.Sprintf(check, "a_b.c.n"),
		}
	}
	const from = "locals { x = a_b.c.n }\n"
	const away = "locals { x = var.b }\n"
	checkConditionEvidence(t, tree(1, from, "local.x"), tree(2, away, "local.x"), "a_b.c", "n", StateUnverifiable)
	checkConditionEvidence(t, tree(1, away, "local.x"), tree(2, from, "local.x"), "a_b.c", "n", StateUnverifiable)
	checkConditionEvidence(t, tree(1, "", "var.b"), tree(2, "", "var.b"), "a_b.c", "n", StateCovered)
	checkConditionEvidence(t, tree(1, "", "a_b.c.n"), tree(2, "", "var.b"), "a_b.c", "n", StateCovered)
	opaque := tree(1, "", "var.b")
	opaque["other.tf.json"] = `{"check":{"hidden":{"assert":{"condition":"${a_b.c.n != 2}","error_message":"no"}}}}`
	checkConditionEvidence(t, opaque, tree(2, "", "var.b"), "a_b.c", "n", StateUnverifiable)
	checkConditionEvidence(t, tree(2, "", "var.b"), opaque, "a_b.c", "n", StateUnverifiable)
}
