package behaviour

import (
	"fmt"
	"path"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/facts"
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
		{"count index", "count = 2\n" + post("count.index"), "", StateUnverifiable},
		{"each unrelated", "for_each = var.b\n" + post("each.key"), "", StateUnverifiable},
		{"missing count", post("count.index"), "", StateUnverifiable},
		{"each on another owner", "", "resource \"a_b\" \"d\" {\nfor_each = var.b\n" + post("each.key") + "}\n", StateCovered},
		{"each reads argument", "", "resource \"a_b\" \"d\" {\nfor_each = { key = a_b.c.n }\n" + post("each.value") + "}\n", StateUnverifiable},
		{"count reads argument", "", "resource \"a_b\" \"d\" {\ncount = length(a_b.c.n)\n" + post("count.index") + "}\n", StateUnverifiable},
		{"other self attribute", post("self.keep"), "", StateUnverifiable},
		{"another self", "", "resource \"a_b\" \"d\" {\n" + post("self.n") + "}\n", StateCovered},
		{"precondition", "", "resource \"a_b\" \"d\" {\nlifecycle {\n" + condition("precondition", direct) + "}\n}\n", StateUnverifiable},
		{"output", "", "output \"o\" {\nvalue = 1\n" + condition("precondition", direct) + "}\n", StateUnverifiable},
		{"check", "", check(direct), StateUnverifiable},
		{"validation", "", "variable \"token\" {\n" + condition("validation", "coalesce(var.token, "+direct+")") + "}\n", StateUnverifiable},
		{"through another resource", "", "resource \"a_b\" \"d\" { n = a_b.c.n }\n" + check("a_b.d.n"), StateUnverifiable},
		{"through an indexed resource", "", "resource \"a_b\" \"d\" {\ncount = 1\nn = a_b.c.n\n}\n" + check("a_b.d[0].n"), StateUnverifiable},
		{"through a computed result", "", "data \"a_b\" \"d\" { input = a_b.c.n }\n" + check("data.a_b.d.result"), StateUnverifiable},
		{"through a block", "", "data \"a_b\" \"d\" {\nrule { id = a_b.c.n }\n}\n" + check("data.a_b.d.result"), StateUnverifiable},
		{"nested provider argument", "", "resource \"a_b\" \"d\" {\n rule { provider = a_b.c }\n}\n" + check("a_b.d.result"), StateUnverifiable},
		{"nested providers map", "", "resource \"a_b\" \"d\" {\n rule { providers = { main = a_b.c } }\n}\n" + check("a_b.d.result"), StateUnverifiable},
		{"missing resource labels", "", "resource {}\n" + check(direct), StateUnverifiable},
		{"other resource", "", "resource \"a_b\" \"d\" { n = var.b }\n" + check("a_b.d.n"), StateCovered},
		{"other data source", "", "data \"a_b\" \"c\" { n = var.b }\n" + check("data.a_b.c.n"), StateCovered},
		{"data postcondition", "", "data \"a_b\" \"d\" {\nlifecycle {\n" + condition("postcondition", direct) + "}\n}\n", StateUnverifiable},
		{"data self", "", "data \"a_b\" \"d\" {\nn = var.b\n" + post("self.n") + "}\n", StateCovered},
		{"qualified resource", "", check("resource.a_b.c.n"), StateUnverifiable},
		{"qualified unrelated field", "", check("resource.a_b.c.keep"), StateUnverifiable},
		{"whole reference", "", check("jsonencode(a_b.c)"), StateUnverifiable},
		{"indirect attribute", "", check("a_b.c[var.b]"), StateUnverifiable},
		{"instance", "count = 1\n", check("a_b.c[0].n"), StateUnverifiable},
		{"splat", "count = 1\n", check("join(\",\", a_b.c[*].n)"), StateUnverifiable},
		{"locals", "", chain + check("local.next"), StateUnverifiable},
		{"unused local", "", chain + check("var.b"), StateCovered},
		{"shared local", "", "locals { x = var.b }\n" + check("coalesce(local.x, local.x)"), StateCovered},
		{"local of another attribute", "", "locals { other = a_b.c.keep }\n" + check("local.other"), StateUnverifiable},
		{"missing local", "", check("local.missing"), StateUnverifiable},
		{"unrelated cycle", "", "locals { x = local.y }\nlocals { y = local.x }\n" + check("local.y"), StateCovered},
		{"cycle with a read", "", "locals { x = coalesce(local.y, a_b.c.n) }\nlocals { y = local.x }\n" + check("local.y"), StateUnverifiable},
		{"whole local", "", "locals { obj = a_b.c }\n" + check("local.obj[var.b]"), StateUnverifiable},
		{"two-part data reference", "", check("data.a_b"), StateUnverifiable},
		{"unresolved module output", "", check("module.other.result"), StateUnverifiable},
		{"message only", "", strings.Replace(check("var.b"), "conflict", "${a_b.c.n}", 1), StateUnverifiable},
		{"provider condition block", "", "resource \"a_b\" \"d\" {\nassert { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider validation", "", "resource \"a_b\" \"d\" {\nvalidation { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider precondition", "", "resource \"a_b\" \"d\" {\nprecondition { condition = a_b.c.n }\n}\n", StateCovered},
		{"provider nested precondition", "", "resource \"a_b\" \"d\" {\nrule {\nprecondition { condition = a_b.c.n }\n}\n}\n", StateCovered},
		{"check data argument", "", "check \"ok\" {\ndata \"a_b\" \"d\" { condition = a_b.c.n }\n" + condition("assert", "var.b") + "}\n", StateUnverifiable},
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
		{"null source", "child", "module \"x\" { source = true ? null : \"./child\" }\n", output("a_b.c.n"), "", StateUnverifiable},
		{"call count", ".", "module \"x\" {\n source = \"./child\"\n count = a_b.c.n == \"new\" ? 1 : 0\n x = 1\n}\n", validate, "", StateUnverifiable},
		{"call for_each", ".", "module \"x\" {\n source = \"./child\"\n for_each = a_b.c.n == \"new\" ? {k=1} : {}\n x = 1\n}\n", validate, "", StateUnverifiable},
		{"call count two levels", ".", "module \"x\" {\n source = \"./child\"\n count = a_b.c.n == \"new\" ? 1 : 0\n}\n", call("./inner", "1"), validate, StateUnverifiable},
		{"call length", ".", "module \"x\" {\n source = \"./child\"\n count = a_b.c.n == \"new\" ? 1 : 0\n}\n" + fmt.Sprintf(check, "length(module.x)"), output("1"), "", StateUnverifiable},
		{"registry count", ".", "module \"x\" {\n source = \"example/name/provider\"\n count = a_b.c.n == \"new\" ? 1 : 0\n}\n", "", "", StateUnverifiable},
		{"git for_each", ".", "module \"x\" {\n source = \"git::https://example.com/m.git\"\n for_each = a_b.c.n == \"new\" ? {k=1} : {}\n}\n", "", "", StateUnverifiable},
		{"call depends_on", ".", "module \"x\" {\n source = \"./child\"\n depends_on = [a_b.c]\n x = 1\n}\n", validate, "", StateUnverifiable},
		{"inherited default", ".", "provider \"aws\" { region = a_b.c.n }\n" + call("./child", "1"), input + "data \"aws_b\" \"d\" {}\n" + fmt.Sprintf(check, "data.aws_b.d.id"), "", StateUnverifiable},
		{"caller alias unresolved", ".", "provider \"aws\" {\n alias = \"west\"\n region = a_b.c.n\n}\n" + call("./child", "1"), input + "data \"aws_b\" \"d\" { provider = aws.east }\n" + fmt.Sprintf(check, "data.aws_b.d.id"), "", StateUnverifiable},
		{"passed alias", ".", "provider \"aws\" {\n alias = \"west\"\n region = a_b.c.n\n}\n" + call("./child", "1\n providers = { aws = aws.west }"), validate, "", StateUnverifiable},
		{"mapped child alias", ".", "provider \"aws\" { region = a_b.c.n }\nprovider \"aws\" { alias = \"west\" }\n" + call("./child", "1\n providers = { aws.east = aws.west }"), validate, "", StateCovered},
		{"unknown provider map", ".", call("./child", "1\n providers = var.bindings"), validate, "", StateUnverifiable},
		{"no provider inherited", ".", "provider \"aws\" {\n alias = \"west\"\n region = a_b.c.n\n}\n" + call("./child", "1"), validate, "", StateCovered},
		{"down validation", ".", down, validate, "", StateUnverifiable},
		{"down precondition", ".", down, input + localBinding + fmt.Sprintf(check, "local.next"), "", StateUnverifiable},
		{"down twice", ".", down, input + localBinding + call("./inner", "local.next"), validate, StateUnverifiable},
		{"down unrelated input", ".", down, input + "variable \"y\" { default = 1 }\n" + fmt.Sprintf(check, "var.y"), "", StateUnverifiable},
		{"down other field", ".", call("./child", "a_b.c.keep"), validate, "", StateUnverifiable},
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
		{"up unrelated output", "child", up, input + output("var.x") + "output \"other\" { value = a_b.c.n }\n", "", StateUnverifiable},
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

func TestConditionBlockReads(t *testing.T) {
	t.Parallel()
	const assertion = `
check "ok" {
  assert {
    condition = %s != var.a
    error_message = "bad"
  }
}
`
	const pre = `
  lifecycle {
    precondition {
      condition = var.a != "new"
      error_message = "bad"
    }
  }
}
`
	const dynamic = `
resource "a_b" "d" {
  dynamic "rule" {
    for_each = %s
    %s
    content { key = %s.value }
  }
}
`
	const scoped = `
check "ok" {
  data "a_b" "d" { n = %s }
  assert {
    condition = data.a_b.d.n != var.a
    error_message = "bad"
  }
}
`
	for _, tc := range []struct{ name, extra, want string }{
		{"owner count", "resource \"a_b\" \"d\" {\n count = a_b.c.n == \"new\" ? 1 : 0\n" + pre, StateUnverifiable},
		{"owner for_each", "resource \"a_b\" \"d\" {\n for_each = a_b.c.n == \"new\" ? {k=1} : {}\n" + pre, StateUnverifiable},
		{"owner independent", "resource \"a_b\" \"d\" {\n count = 1\n" + pre, StateCovered},
		{"explicit dependency", "resource \"a_b\" \"d\" {\n depends_on = [a_b.c]\n" + pre, StateUnverifiable},
		{"computed sibling", "resource \"a_b\" \"d\" {\n bucket = null\n bucket_prefix = a_b.c.n\n}\n" + fmt.Sprintf(assertion, "a_b.d.bucket"), StateUnverifiable},
		{"no provider configuration", "resource \"a_b\" \"d\" {\n provider = aws.x\n" + pre, StateCovered},
		{"provider configuration", "provider \"aws\" {\n alias = \"x\"\n region = a_b.c.n\n}\nresource \"a_b\" \"d\" {\n provider = aws.x\n" + pre, StateUnverifiable},
		{"quoted provider reference", "provider \"aws\" {\n alias = \"west\"\n region = a_b.c.n\n}\nresource \"a_b\" \"d\" {\n provider = \"aws.west\"\n" + pre, StateUnverifiable},
		{"explicit overrides default", "provider \"aws\" { region = a_b.c.n }\nprovider \"aws\" { alias = \"west\" }\nresource \"aws_b\" \"d\" {\n provider = aws.west\n" + pre, StateCovered},
		{"explicit ephemeral provider", "provider \"aws\" {\n alias = \"west\"\n region = a_b.c.n\n}\nephemeral \"aws_b\" \"d\" {\n provider = \"aws.west\"\n" + pre, StateUnverifiable},
		{"long provider traversal", "resource \"a_b\" \"d\" {\n provider = aws.west.extra\n" + pre, StateUnverifiable},
		{"numeric provider", "resource \"a_b\" \"d\" {\n provider = 1\n" + pre, StateUnverifiable},
		{"null string provider", "resource \"a_b\" \"d\" {\n provider = true ? null : \"aws\"\n" + pre, StateUnverifiable},
		{"missing alias", "provider \"aws\" { region = var.b }\nresource \"a_b\" \"d\" {\n provider = aws.x\n" + pre, StateUnverifiable},
		{"other alias", "provider \"aws\" {\n alias = \"x\"\n region = a_b.c.n\n}\nprovider \"aws\" {\n alias = \"y\"\n region = var.b\n}\nresource \"a_b\" \"d\" {\n provider = aws.y\n" + pre, StateCovered},
		{"default resource", "provider \"aws\" { region = a_b.c.n }\nresource \"aws_b\" \"d\" {\n" + pre, StateUnverifiable},
		{"default data", "provider \"aws\" { region = a_b.c.n }\ndata \"aws_b\" \"d\" {}\n" + fmt.Sprintf(assertion, "data.aws_b.d.id"), StateUnverifiable},
		{"default ephemeral", "provider \"aws\" { region = a_b.c.n }\nephemeral \"aws_b\" \"d\" {}\n" + fmt.Sprintf(assertion, "ephemeral.aws_b.d.id"), StateUnverifiable},
		{"default scoped data", "provider \"aws\" { region = a_b.c.n }\n" + strings.ReplaceAll(fmt.Sprintf(scoped, "var.b"), "a_b", "aws_b"), StateUnverifiable},
		{"different provider", "provider \"aws\" { region = a_b.c.n }\nresource \"a_b\" \"d\" {\n" + pre, StateCovered},
		{"iterator", fmt.Sprintf(dynamic, "var.b", "", "rule") + fmt.Sprintf(assertion, "a_b.d.result"), StateCovered},
		{"custom iterator", fmt.Sprintf(dynamic, "var.b", "iterator = item", "item") + fmt.Sprintf(assertion, "a_b.d.result"), StateCovered},
		{"iterator source", fmt.Sprintf(dynamic, "[a_b.c.n]", "iterator = item", "item") + fmt.Sprintf(assertion, "a_b.d.result"), StateUnverifiable},
		{"ephemeral", "ephemeral \"a_b\" \"d\" { n = var.b }\n" + fmt.Sprintf(assertion, "ephemeral.a_b.d.id"), StateCovered},
		{"ephemeral dependency", "ephemeral \"a_b\" \"d\" { n = a_b.c.n }\n" + fmt.Sprintf(assertion, "ephemeral.a_b.d.id"), StateUnverifiable},
		{"scoped data", fmt.Sprintf(scoped, "var.b"), StateCovered},
		{"scoped dependency", fmt.Sprintf(scoped, "a_b.c.n"), StateUnverifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := func(n string) map[string]string {
				return map[string]string{"main.tf": evidenceVars + "resource \"a_b\" \"c\" { n = \"" + n + "\" }\n" + tc.extra}
			}
			checkConditionEvidence(t, tree("old"), tree("new"), "a_b.c", "n", tc.want)
		})
	}
}

func TestConditionCallers(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"examples/demo", "tests/demo", "wrappers", "modules/examples/demo", "modules/demo", "examples2"} {
		t.Run(dir, func(t *testing.T) {
			tree := func(n int) map[string]string {
				return map[string]string{
					"main.tf": fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\noutput \"o\" { value = a_b.c.n }\n", n),
					dir + "/main.tf": fmt.Sprintf(`module "x" { source = %q }
module "external" {
 source = "example/name/provider"
 x = module.x.o
}
`, strings.Repeat("../", strings.Count(dir, "/")+1)),
				}
			}
			want := StateCovered
			if dir == "modules/demo" || dir == "examples2" {
				want = StateUnverifiable
			}
			checkConditionEvidence(t, tree(1), tree(2), "a_b.c", "n", want)
			// A change in the caller itself can still feed a child condition.
			file := dir + "/main.tf"
			caller := func(n int) map[string]string {
				return map[string]string{
					file:      fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\nmodule \"x\" {\n source = %q\n x = a_b.c.n\n}\n", n, strings.Repeat("../", strings.Count(dir, "/")+1)),
					"main.tf": "variable \"x\" {\n validation {\n condition = var.x > 0\n error_message = \"bad\"\n }\n}\n",
				}
			}
			tr := find(t, runPair(t, caller(1), caller(2), ""), file, "a_b.c", "n")
			if !strings.Contains(str(tr.Reason), reasonCondition) {
				t.Errorf("missing condition on caller change: %+v", tr)
			}
		})
	}
}

// A directory excluded as a standalone caller can be part of the module
// being reviewed. The example can pass reserved = 3 while a caller passes 2.
func TestConditionCalledDirectories(t *testing.T) {
	t.Parallel()
	const inputs = "variable \"x\" {}\nvariable \"reserved\" {}\n"
	const validation = `variable "reserved" {}
variable "x" {
  validation {
    condition = var.x != var.reserved
    error_message = "reserved"
  }
}
`
	forward := func(src string) string {
		return inputs + fmt.Sprintf("module \"next\" {\n source = %q\n x = var.x\n reserved = var.reserved\n}\n", src)
	}
	for _, dir := range []string{"wrappers", "examples/demo", "tests/demo"} {
		t.Run(dir, func(t *testing.T) {
			tree := func(n int, src, next string) map[string]string {
				return map[string]string{
					"main.tf": fmt.Sprintf(`variable "reserved" {}
resource "a_b" "c" { n = %d }
module "x" {
  source = "./%s"
  x = a_b.c.n
  reserved = var.reserved
}
`, n, src),
					"other/main.tf":         inputs,
					dir + "/main.tf":        forward(next),
					dir + "/inner/main.tf":  validation,
					dir + "/safe/main.tf":   inputs,
					dir + "/bridge/main.tf": forward("../inner"),
				}
			}
			for _, next := range []string{"./inner", "./bridge", "example/name/provider"} {
				t.Run(next, func(t *testing.T) {
					checkConditionEvidence(t, tree(1, dir, next), tree(2, dir, next), "a_b.c", "n", StateUnverifiable)
				})
			}
			checkConditionEvidence(t, tree(1, dir, "./inner"), tree(2, "other", "./inner"), "a_b.c", "n", StateUnverifiable)
			checkConditionEvidence(t, tree(1, "other", "./inner"), tree(2, dir, "./inner"), "a_b.c", "n", StateUnverifiable)
			checkConditionEvidence(t, tree(1, dir, "./safe"), tree(2, dir, "./safe"), "a_b.c", "n", StateCovered)
		})
	}
}

func TestConditionOpaqueCallers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, changed, caller string
	}{
		{"override", ".", "consumer"},
		{"changed wrapper and example", "wrappers", "examples/demo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := path.Join(tc.changed, "main.tf")
			tree := func(n int) map[string]string {
				return map[string]string{
					file:                       fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\noutput \"o\" { value = a_b.c.n }\n", n),
					tc.caller + "/override.tf": fmt.Sprintf("locals { x = %d }\n", n),
				}
			}
			r := runPair(t, tree(1), tree(2), "")
			tr := find(t, r, file, "a_b.c", "n")
			if !strings.Contains(str(tr.Reason), reasonCondition) {
				t.Errorf("an override can hide a caller of the changed output: %+v", tr)
			}
		})
	}
}

// Even when a change touches both locations, a standalone example cannot
// make a change in the module depend on the example's consumers.
func TestConditionMixedChanges(t *testing.T) {
	t.Parallel()
	tree := func(n int) map[string]string {
		return map[string]string{
			"main.tf":               fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\noutput \"o\" { value = a_b.c.n }\n", n),
			"wrappers/main.tf":      fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\n", n),
			"examples/demo/main.tf": "module \"x\" { source = \"../../\" }\nmodule \"external\" {\n source = \"example/name/provider\"\n x = module.x.o\n}\n",
		}
	}
	checkConditionEvidence(t, tree(1), tree(2), "a_b.c", "n", StateCovered)
	for _, file := range []string{"examples/demo/README.md", "examples/demo/main.tf"} {
		t.Run(file, func(t *testing.T) {
			base, head := tree(1), tree(2)
			for _, f := range []map[string]string{base, head} {
				f["wrappers/main.tf"] += "output \"o\" { value = a_b.c.n }\n"
				f["examples/demo/main.tf"] += "module \"w\" { source = \"../../wrappers\" }\nmodule \"other\" {\n source = \"example/name/provider\"\n x = module.w.o\n}\n"
			}
			if file == "examples/demo/README.md" {
				base[file], head[file] = "# Old\n", "# New\n"
			} else {
				base[file] += "locals { n = 1 }\n"
				head[file] += "locals { n = 2 }\n"
			}
			checkConditionEvidence(t, base, head, "a_b.c", "n", StateCovered)
			// In the same comparison the wrapper change must still follow
			// the changed example's call to the external module.
			tr := find(t, runPair(t, base, head, ""), "wrappers/main.tf", "a_b.c", "n")
			if !strings.Contains(str(tr.Reason), reasonCondition) {
				t.Errorf("missing condition on wrapper change: %+v", tr)
			}
		})
	}
	// The same example counts when reached from an unchanged ordinary module.
	base, head := tree(1), tree(2)
	for _, f := range []map[string]string{base, head} {
		f["modules/consumer/main.tf"] = "module \"demo\" { source = \"../../examples/demo\" }\n"
	}
	checkConditionEvidence(t, base, head, "a_b.c", "n", StateUnverifiable)
	base, head = tree(1), tree(2)
	head["moved.txt"] = head["examples/demo/main.tf"]
	delete(head, "examples/demo/main.tf")
	checkConditionEvidence(t, base, head, "a_b.c", "n", StateCovered)
}

// Many distinct bindings and many callers cannot multiply the graph walk.
func TestConditionProviderBudget(t *testing.T) {
	t.Parallel()
	g := newConditionGraph(nil)
	g.providers["aws"] = map[string]bool{".": true}
	unrelated := planBlock{"other", "a_b.c"}
	g.add(unrelated)
	links := map[planBlock][]planBlock{}
	for i := range 12 {
		call := planBlock{".", fmt.Sprintf("@module.x%d", i)}
		g.calls[call] = "child"
		links[planBlock{"child", "@calls"}] = append(links[planBlock{"child", "@calls"}], call)
	}
	affected := map[planBlock]string{}
	g.walk([]planBlock{{"child", "provider.other.west"}, {"child", "provider.other.east"}}, "", links, affected)
	if _, ok := affected[unrelated]; ok {
		t.Error("an unconfigured provider should not exhaust the caller search")
	}
	g.walk([]planBlock{{"child", "provider.aws.west"}, {"child", "provider.aws.east"}}, "", links, affected)
	if _, ok := affected[unrelated]; !ok {
		t.Error("exhausted provider search must refuse coverage")
	}
}

func TestConditionBudget(t *testing.T) {
	t.Parallel()
	// Only paths through the unreadable caller carry a review tool limit.
	deep := "locals { x = " + strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100) + " }\n"
	big := "# " + strings.Repeat("x", 3<<20)
	const export = "output \"o\" { value = a_b.c.n }\n"
	const checked = "output \"o\" {\n value = a_b.c.n\n precondition {\n condition = a_b.c.n > 0\n error_message = \"bad\"\n }\n}\n"
	for _, tc := range []struct {
		name, caller, base, head, output, want, limit string
	}{
		{"parser", "other", deep, deep, export, StateUnverifiable, LimitParser},
		{"file size", "other", big, big, export, StateUnverifiable, LimitFileSize},
		{"different limits", "other", deep, big, export, StateUnverifiable, ""},
		{"malformed too", "other", deep, "bad {", export, StateUnverifiable, ""},
		{"condition too", "other", deep, deep, checked, StateUnverifiable, ""},
		{"no export", "other", deep, deep, "", StateCovered, ""},
		{"ignored parser", "examples/demo", deep, deep, export, StateCovered, ""},
		{"ignored size", "wrappers", big, big, export, StateCovered, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := func(n int, caller string) map[string]string {
				return map[string]string{
					"main.tf":              fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\n", n) + tc.output,
					tc.caller + "/main.tf": caller,
				}
			}
			r := runPair(t, files(1, tc.base), files(2, tc.head), "")
			tr := find(t, r, "main.tf", "a_b.c", "n")
			got := stateByID(evalWith(t, r, ladder(t, "", evidenceCoverage)), tr.ID)
			if tr.Limit != tc.limit || got.Limit != tc.limit || got.State != tc.want {
				t.Errorf("trigger limit %q, got %s (%q), want %s (%q)", tr.Limit, got.State, got.Limit, tc.want, tc.limit)
			}
		})
	}
	// The larger unchanged file fits one scan per revision, not two.
	tree := func(n int) string {
		return writeTree(t, map[string]string{
			"main.tf":       fmt.Sprintf("resource \"a_b\" \"c\" { n = %d }\n", n),
			"other/main.tf": "locals { values = [" + strings.Repeat("1,", 2000) + "] }\n",
		})
	}
	base, head := tree(1), tree(2)
	for _, tc := range []struct {
		budget int64
		want   string
	}{{12000, ""}, {1, LimitParser}} {
		lim := facts.DefaultLimits.StartRun()
		lim.MaxRunTokens = tc.budget
		r, err := Run(Options{Base: base, Head: head, Limits: lim})
		if err != nil {
			t.Fatal(err)
		}
		tr := onlyTrigger(t, r)
		if tr.Limit != tc.want || evalOne(tr, noLadder()).Limit != tc.want {
			t.Errorf("%d tokens: %+v", tc.budget, tr)
		}
	}
}
