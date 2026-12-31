package behaviour

import (
	"fmt"
	"path"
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
		{"ephemeral lifecycle", "", "ephemeral \"a_b\" \"d\" {\nlifecycle {\n" + condition("precondition", direct) + "}\n}\n", StateUnverifiable},
		{"count index", "count = 2\n" + post("count.index"), "", StateCovered},
		{"each unrelated", "for_each = var.b\n" + post("each.key"), "", StateCovered},
		{"missing count", post("count.index"), "", StateUnverifiable},
		{"each outside owner", "", "locals { key = each.key }\n" + check("local.key"), StateUnverifiable},
		{"each reads argument", "", "resource \"a_b\" \"d\" {\nfor_each = { key = a_b.c.n }\n" + post("each.value") + "}\n", StateUnverifiable},
		{"count reads argument", "", "resource \"a_b\" \"d\" {\ncount = length(a_b.c.n)\n" + post("count.index") + "}\n", StateUnverifiable},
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
	r := runPair(t, tree("lower", "[1]", `resource "a_b" "e" { n = 1 }`), tree("upper", "[2]", `resource "a_b" "e" { n = 2 }
resource "a_b" "d" { n = 1 }`), "")
	if len(r.Triggers) < 4 {
		t.Fatal("expected a wrapper, for_each, literal and new resource")
	}
	literal := find(t, r, "main.tf", "a_b.e", "n")
	for _, tr := range r.Triggers {
		if strings.Contains(deref(tr.Reason), reasonCondition) != (tr.ID == literal.ID) {
			t.Errorf("condition should affect only %s, got %s: %v", literal.ID, tr.ID, deref(tr.Reason))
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

	// A caller with no .tf files can still read an exported value.
	for _, file := range []string{"main.tf.json", "main.tofu", "main.tofu.json", ".hidden.tf.json", "README.md"} {
		t.Run(file, func(t *testing.T) {
			const export = "output \"o\" { value = a_b.c.n }\n"
			base, head := tree(1, export, "var.b"), tree(2, export, "var.b")
			base["caller/"+file], head["caller/"+file] = "{}", "{}"
			want := StateUnverifiable
			if file == ".hidden.tf.json" || file == "README.md" {
				want = StateCovered
			}
			checkConditionEvidence(t, base, head, "a_b.c", "n", want)
		})
	}
	added := tree(2, "", "var.b")
	added["child/main.tf"] = "output \"o\" { value = 1 }\n"
	checkConditionEvidence(t, tree(1, "", "var.b"), added, "a_b.c", "n", StateCovered)
	checkConditionEvidence(t, added, tree(1, "", "var.b"), "a_b.c", "n", StateCovered)
	broken := tree(1, "", "var.b")
	broken["child/main.tf"] = "invalid {"
	checkConditionEvidence(t, broken, added, "a_b.c", "n", StateCovered)
	checkConditionEvidence(t, added, broken, "a_b.c", "n", StateCovered)
}

// The example calls the changed directory directly. Its plan cannot show
// the effect on a condition in a parent, child or sibling module.
func TestConditionModules(t *testing.T) {
	t.Parallel()
	call := func(source, input string) string {
		return fmt.Sprintf("module \"x\" {\n source = %q\n x = %s\n}\n", source, input)
	}
	output := func(value string) string { return "output \"o\" { value = " + value + " }\n" }
	const (
		check        = "output \"ok\" {\n value = true\n precondition {\n condition = %s != \"new\"\n error_message = \"no\"\n }\n}\n"
		validate     = "variable \"x\" {\n validation {\n condition = var.x != \"new\"\n error_message = \"no\"\n }\n}\n"
		input        = "variable \"x\" {}\n"
		localBinding = "locals { next = var.x }\n"
	)
	down := call("./child", "a_b.c.n")
	up := call("./child", "null") + fmt.Sprintf(check, "module.x.o")
	for _, c := range []struct {
		name, dir, root, child, grandchild, want string
	}{
		{"down validation", ".", down, validate, "", StateUnverifiable},
		{"down precondition", ".", down, input + localBinding + fmt.Sprintf(check, "local.next"), "", StateUnverifiable},
		{"down twice", ".", down, input + localBinding + call("./inner", "local.next"), validate, StateUnverifiable},
		{"down unrelated input", ".", down, input + "variable \"y\" { default = 1 }\n" + fmt.Sprintf(check, "var.y"), "", StateCovered},
		{"down other field", ".", call("./child", "a_b.c.keep"), validate, "", StateCovered},
		{"down no condition", ".", down, input, "", StateCovered},
		{"unrelated directory", ".", "", validate, "", StateCovered},
		{"up", "child", up, input + output("a_b.c.n"), "", StateUnverifiable},
		{"up twice", "child/inner", up, input + call("./inner", "var.x") + output("module.x.o"), input + output("a_b.c.n"), StateUnverifiable},
		{"up through a local", "child", up, input + "locals { n = a_b.c.n }\n" + output("local.n"), "", StateUnverifiable},
		{"up indexed", "child", strings.Replace(call("./child", "null"), "source =", "count = 1\n source =", 1) + fmt.Sprintf(check, "module.x[0].o"), input + output("a_b.c.n"), "", StateUnverifiable},
		{"up whole module unrelated", "child", call("./child", "null") + fmt.Sprintf(check, "jsonencode(module.x)"), input + output("var.x"), "", StateCovered},
		{"up indirect module", "child", call("./child", "null") + fmt.Sprintf(check, "module[var.name].o"), input + output("a_b.c.n"), "", StateUnverifiable},
		{"up missing output", "child", up, input, "", StateUnverifiable},
		{"up unreadable caller", "child", "invalid {", output("a_b.c.n"), "", StateUnverifiable},
		{"up unknown source", "child", "module \"x\" { source = var.src }\n" + fmt.Sprintf(check, "module.x.o"), output("a_b.c.n"), "", StateUnverifiable},
		{"up invalid source", "child", "module \"x\" { source = 3 }\n" + fmt.Sprintf(check, "module.x.o"), output("a_b.c.n"), "", StateUnverifiable},
		{"up then down to sibling", "child", call("./child", "null") + "module \"y\" {\n source = \"./child/inner\"\n x = module.x.o\n}\n", input + output("a_b.c.n"), validate, StateUnverifiable},
		{"parent path", ".", output("a_b.c.n"), call("../", "null") + fmt.Sprintf(check, "module.x.o"), "", StateUnverifiable},
		{"up unrelated output", "child", up, input + output("var.x") + "output \"other\" { value = a_b.c.n }\n", "", StateCovered},
		{"up no condition", "child", call("./child", "null"), input + output("a_b.c.n"), "", StateCovered},
		{"up twice unrelated", "child/inner", up, input + call("./inner", "var.x") + output("module.x.o"), input + output("var.x"), StateCovered},
		{"pass through", ".", down + fmt.Sprintf(check, "module.x.o"), input + output("var.x"), "", StateUnverifiable},
		{"different caller", ".", down + "module \"y\" {\nsource = \"./child\"\nx = 1\n}\n", validate, "", StateUnverifiable},
		{"unknown child", ".", down, "", "", StateUnverifiable},
		{"unreadable child", ".", down, "bad {", "", StateUnverifiable},
		{"registry", ".", call("example/name/provider", "a_b.c.n"), "", "", StateUnverifiable},
		{"git", ".", call("git::https://example.com/m.git", "a_b.c.n"), "", "", StateUnverifiable},
		{"external other input", ".", call("example/name/provider", "var.b"), "", "", StateCovered},
		{"external providers", ".", call("example/name/provider", "var.b\n providers = { a = a.alias }"), "", "", StateCovered},
		{"external child of child", ".", down, input + call("example/name/provider", "var.x"), "", StateUnverifiable},
		{"local child with unknown read", ".", down, input + fmt.Sprintf(check, "local.missing"), "", StateUnverifiable},
		{"for_each in call", ".", "module \"x\" {\nsource = \"./child\"\nfor_each = { key = a_b.c.n }\nx = each.value\n}\n", validate, "", StateUnverifiable},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := path.Join(c.dir, "main.tf")
			tree := func(n string) map[string]string {
				files := map[string]string{"main.tf": c.root}
				if c.child != "" {
					files["child/main.tf"] = c.child
				}
				if c.grandchild != "" {
					files["child/inner/main.tf"] = c.grandchild
				}
				files[file] += evidenceVars + "resource \"a_b\" \"c\" {\n n = \"" + n + "\"\n keep = \"other\"\n}\n"
				return files
			}
			r := runPair(t, tree("old"), tree("new"), "")
			tr := find(t, r, file, "a_b.c", "n")
			cov := strings.Replace(evidenceCoverage, `"m":"."`, `"m":"`+c.dir+`"`, 1)
			got := stateByID(evalWith(t, r, ladder(t, "", cov)), tr.ID)
			if got.State != c.want || c.want == StateUnverifiable && !strings.Contains(got.Reason, reasonCondition) {
				t.Errorf("got %s (%s), want %s", got.State, got.Reason, c.want)
			}
		})
	}
}
