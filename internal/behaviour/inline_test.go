package behaviour

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modulestf/facts/internal/facts"
)

// sqsQueue is a queue module whose name goes through locals.
func sqsQueue(static, name string) map[string]string {
	return map[string]string{"main.tf": `variable "name" {
  type    = string
  default = null
}
variable "fifo" {
  type    = bool
  default = false
}
variable "prefix" {
  type    = bool
  default = false
}
locals {
  name        = try(trimsuffix(var.name, ".fifo"), "")
  static_name = ` + static + `
}
resource "aws_sqs_queue" "this" {
  name = ` + name + `
}
`}
}

// A resource argument that moves behind a local is the same expression once
// the locals are in place: no unknown propagation, and an L1 sweep over the
// variables. The local's own change gets the sweep too.
func TestInlineLocalsSweep(t *testing.T) {
	t.Parallel()
	r := runPair(t,
		sqsQueue(`var.fifo ? var.name : local.name`, `var.prefix ? null : (var.fifo ? "${local.name}.fifo" : local.name)`),
		sqsQueue(`var.fifo ? "${local.name}.fifo" : local.name`, `var.prefix ? null : local.static_name`), "")
	if len(r.Triggers) != 2 {
		t.Fatalf("triggers %v", categories(r))
	}
	local, arg := r.Triggers[0], r.Triggers[1]
	const name = `try(trimsuffix(var.name, ".fifo"), "")`
	if str(local.BaseExpr) != "var.fifo ? var.name : "+name || str(local.HeadExpr) != `var.fifo ? "${`+name+`}.fifo" : `+name {
		t.Errorf("local: %s -> %s", str(local.BaseExpr), str(local.HeadExpr))
	}
	if str(arg.BaseExpr) != str(arg.HeadExpr) || slices.Contains(arg.AlsoCategories, CatUnknownPropagation) || !slices.Equal(arg.Levels, []string{LevelL1}) {
		t.Errorf("argument: %+v", arg)
	}
	for _, tr := range r.Triggers {
		if len(tr.Cases) == 0 || tr.Limit != "" || len(tr.ContextualRefs) != 0 || !tr.Pure {
			t.Errorf("%s: cases %d limit %q refs %v", tr.ID, len(tr.Cases), tr.Limit, tr.ContextualRefs)
		}
	}
	if n := len(arg.ReferencedInputs); n != 3 {
		t.Errorf("argument reads %d variables, want 3", n)
	}
}

// Two expressions that differ with the locals in place keep the candidate.
func TestInlineLocalsStillDiffer(t *testing.T) {
	t.Parallel()
	r := runPair(t, sqsQueue(`local.name`, `var.name`), sqsQueue(`local.name`, `local.static_name`), "")
	if !slices.Contains(categories(r), CatUnknownPropagation) {
		t.Errorf("categories %v", categories(r))
	}
}

// Each revision reads its own locals.
func TestInlineLocalsPerRevision(t *testing.T) {
	t.Parallel()
	mod := func(l, v string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = " + l + "\n}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	r := runPair(t, mod(`"b-${var.x}"`, `local.a`), mod(`"h-${var.x}"`, `upper(local.a)`), "")
	for _, tr := range r.Triggers {
		if str(tr.Address) == "output.o" && (str(tr.BaseExpr) != `"b-${var.x}"` || str(tr.HeadExpr) != `upper("h-${var.x}")`) {
			t.Errorf("%s -> %s", str(tr.BaseExpr), str(tr.HeadExpr))
		}
	}
}

func TestInlineLocalsText(t *testing.T) {
	t.Parallel()
	long := `"` + strings.Repeat("x", maxExprBytes) + `"`
	half := `"` + strings.Repeat("x", maxExprBytes/2) + `"`
	chain := func(n int) string {
		var b strings.Builder
		b.WriteString("  c0 = var.x\n")
		for i := 1; i <= n; i++ {
			b.WriteString("  c" + string(rune('0'+i)) + " = local.c" + string(rune('0'+i-1)) + "\n")
		}
		return b.String()
	}
	for name, tc := range map[string]struct{ locals, expr, want string }{
		"parentheses kept off a call":  {"  a = lower(var.x)\n", `[local.a]`, `[lower(var.x)]`},
		"parentheses on a conditional": {"  a = var.x ? 1 : 2\n", `local.a + 1`, `(var.x ? 1 : 2) + 1`},
		"an attribute of an object":    {"  a = { b = var.x }\n", `local.a.b`, `({ b = var.x }).b`},
		"a splat":                      {"  a = [var.x]\n", `local.a[*].b`, `([var.x])[*].b`},
		"two references":               {"  a = var.x\n  b = 1\n", `[local.b, local.a, local.b]`, `[(1), var.x, (1)]`},
		"a resource reference":         {"  a = aws_x.y.id\n", `[local.a]`, `[aws_x.y.id]`},
		"a missing local":              {"", `local.a`, ""},
		"all of local":                 {"  a = 1\n", `local`, ""},
		"an index of local":            {"  a = 1\n", `local["a"]`, ""},
		"a cycle":                      {"  a = local.b\n  b = local.a\n", `local.a`, ""},
		"a chain":                      {chain(8), `[local.c8]`, `[var.x]`},
		"a cycle behind a local":       {"  a = local.b\n  b = local.c\n  c = local.b\n", `local.a`, ""},
		"a number before an index":     {"  a = 1\n", `try(local.a.0, var.x)`, ""},
		"a template with a local":      {"  a = \"app\"\n", `"${local.a}-${var.x}"`, `"${"app"}-${var.x}"`},
		"a template of constants":      {"  a = \"app\"\n", `var.x == "${local.a}-prod"`, ""},
		"a constant call":              {"  a = \"app\"\n", `coalesce(var.x, upper(local.a))`, ""},
		"an empty string":              {"  a = \"\"\n", `coalesce(var.x, local.a)`, `coalesce(var.x, "")`},
		"a call that reads a file":     {"  a = file(var.x)\n", `[local.a]`, ""},
		"a constant beside literals":   {"  a = \"app\"\n", `["${local.a}-p", "x", var.x]`, ""},
		"a heredoc":                    {"  a = <<-T\n    x\n  T\n", `[local.a]`, ""},
		"a for expression":             {"  a = [1]\n", `[for var in local.a : var]`, ""},
		"a for in the local":           {"  a = [for s in local.b : s]\n  b = []\n", `[local.a]`, ""},
		"an impure function":           {"  a = timestamp()\n", `[local.a]`, ""},
		"var with no name":             {"  a = var\n", `[local.a]`, ""},
		"a local over the size":        {"  a = " + long + "\n", `[local.a]`, ""},
		"a result over the size":       {"  a = " + half + "\n", `[local.a, local.a]`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"main.tf": "locals {\n" + tc.locals + "  z = " + tc.expr + "\n}\n"}
			tree, err := facts.ReadTree(writeTree(t, files), facts.DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			v, why, _ := buildView(tree, ".", facts.DefaultLimits)
			if why != "" {
				t.Fatal(why)
			}
			z := v.items["local.z"]
			got, ok := inlineLocals(v, &exprInfo{z.attr.Expr, z.src})
			if ok != (tc.want != "") {
				t.Fatalf("ok %v, want %q", ok, tc.want)
			}
			if ok && got.text() != tc.want {
				t.Errorf("got %s, want %s", got.text(), tc.want)
			}
		})
	}
}

// When one side cannot be inlined both stay as written.
func TestInlinePairBothOrNeither(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = var.x\n  t = timestamp()\n}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	for _, p := range [][2]string{{`[local.a]`, `[local.t]`}, {`[local.t]`, `[local.a]`}} {
		tr := onlyTrigger(t, runPair(t, mod(p[0]), mod(p[1]), ""))
		if str(tr.BaseExpr) != p[0] || str(tr.HeadExpr) != p[1] {
			t.Errorf("%s -> %s", str(tr.BaseExpr), str(tr.HeadExpr))
		}
	}
}

// Only terraform test reads a native test file, so its change is inert while
// it is a regular file no read site reaches.
func TestNativeTestFileInert(t *testing.T) {
	t.Parallel()
	const run = "run \"a\" {\n  command = plan\n}\n"
	base := map[string]string{"main.tf": "locals {}\n"}
	with := func(p, body, main string) map[string]string { return map[string]string{"main.tf": main, p: body} }
	for name, tc := range map[string]struct {
		base, head map[string]string
		inert      bool
	}{
		"added":            {base, with("tests/a.tftest.hcl", run, "locals {}\n"), true},
		"in a submodule":   {base, with("modules/m/tests/a.tftest.hcl", run, "locals {}\n"), true},
		"removed":          {with("tests/a.tftest.hcl", run, "locals {}\n"), base, true},
		"modified":         {with("tests/a.tftest.hcl", run, "locals {}\n"), with("tests/a.tftest.hcl", run+"# c\n", "locals {}\n"), true},
		"renamed":          {with("tests/a.tftest.hcl", run, "locals {}\n"), with("tests/b.tftest.hcl", run, "locals {}\n"), true},
		"renamed from hcl": {with("a.hcl", run, "locals {}\n"), with("tests/b.tftest.hcl", run, "locals {}\n"), false},
		"outside tests":    {base, with("a.tftest.hcl", run, "locals {}\n"), false},
		"another hcl file": {base, with("tests/a.hcl", run, "locals {}\n"), false},
		"read by the module": {with("tests/a.tftest.hcl", run, "locals {\n  a = file(\"${path.module}/tests/a.tftest.hcl\")\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "locals {\n  a = file(\"${path.module}/tests/a.tftest.hcl\")\n}\n"), false},
		"a dynamic read site": {with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), false},
		"a template that is a name": {with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = \"ex-${var.f}\"\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "variable \"f\" {}\nlocals {\n  a = \"ex-${var.f}\"\n}\n"), true},
		"a dynamic path from the root": {with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = file(\"fixtures/${var.f}\")\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "variable \"f\" {}\nlocals {\n  a = file(\"fixtures/${var.f}\")\n}\n"), false},
		"a dynamic module path in a string": {with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = \"${path.module}/fixtures/${var.f}\"\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "variable \"f\" {}\nlocals {\n  a = \"${path.module}/fixtures/${var.f}\"\n}\n"), false},
		"renamed to a document":   {with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), with("README.md", run, "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), false},
		"renamed from a document": {with("README.md", run, "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), with("tests/a.tftest.hcl", run, "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), false},
		"a namespaced function": {map[string]string{"main.tf": "output \"o\" {\n  value = core::fileset(\".\", \"tests/*.tftest.hcl\")\n}\n"},
			with("tests/a.tftest.hcl", run, "output \"o\" {\n  value = core::fileset(\".\", \"tests/*.tftest.hcl\")\n}\n"), false},
		"the module directory": {map[string]string{"main.tf": "module \"h\" {\n  source = \"git::https://example.com/m\"\n  dir = path.module\n}\n"},
			with("tests/a.tftest.hcl", run, "module \"h\" {\n  source = \"git::https://example.com/m\"\n  dir = path.module\n}\n"), false},
		"the root directory": {map[string]string{"main.tf": "output \"o\" {\n  value = format(\"%s/x\", path.root)\n}\n"},
			with("tests/a.tftest.hcl", run, "output \"o\" {\n  value = format(\"%s/x\", path.root)\n}\n"), false},
		"the working directory": {map[string]string{"main.tf": "output \"o\" {\n  value = path . cwd\n}\n"},
			with("tests/a.tftest.hcl", run, "output \"o\" {\n  value = path . cwd\n}\n"), false},
		"an example name": {map[string]string{"main.tf": "locals {\n  name = \"ex-${basename(path.cwd)}\"\n}\n"},
			with("tests/a.tftest.hcl", run, "locals {\n  name = \"ex-${basename(path.cwd)}\"\n}\n"), true},
		"a wildcard fileset": {map[string]string{"main.tf": "locals {\n  a = fileset(\"${path.module}/test*\", \"*.hcl\")\n}\n"},
			with("tests/a.tftest.hcl", run, "locals {\n  a = fileset(\"${path.module}/test*\", \"*.hcl\")\n}\n"), false},
		"a document a dynamic site may climb to": {with("README.md", "a", "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"),
			with("README.md", "b", "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}\")\n}\n"), false},
		"a document beside a dynamic site of another extension": {with("README.md", "a", "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}.json\")\n}\n"),
			with("README.md", "b", "variable \"f\" {}\nlocals {\n  a = file(\"${path.module}/fixtures/${var.f}.json\")\n}\n"), true},
		"any read function": {with("tests/a.tftest.hcl", run, "locals {\n  a = file(\"${path.module}/fixtures/a\")\n}\n"),
			with("tests/a.tftest.hcl", run+"# c\n", "locals {\n  a = file(\"${path.module}/fixtures/a\")\n}\n"), false},
	} {
		if r := runPair(t, tc.base, tc.head, ""); r.Inert != tc.inert {
			t.Errorf("%s: inert %v, want %v (%v)", name, r.Inert, tc.inert, categories(r))
		}
	}
}

// An argument at one revision only keeps its text beside the null of the
// other: a local there is not put in place.
func TestInlineLocalsNotBesideAbsent(t *testing.T) {
	sch := writeJSON(t, "schema.json", absentSchema)
	mod := func(arg string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = var.x\n}\nresource \"aws_thing\" \"t\" {\n" + arg + "}\n"}
	}
	for _, tr := range atAttr(runPair(t, mod(""), mod("  oc = local.a\n"), sch), "aws_thing.t", "oc") {
		if !tr.BaseAbsent || str(tr.HeadExpr) != "local.a" {
			t.Errorf("added: absent %v head %s", tr.BaseAbsent, str(tr.HeadExpr))
		}
	}
	for _, tr := range atAttr(runPair(t, mod("  oc = local.a\n"), mod(""), sch), "aws_thing.t", "oc") {
		if !tr.HeadAbsent || str(tr.BaseExpr) != "local.a" {
			t.Errorf("removed: absent %v base %s", tr.HeadAbsent, str(tr.BaseExpr))
		}
	}
}

// A map or template behind a local never hides the value it singles out: the
// key is a case, and a computed comparison leaves the trigger unverifiable.
func TestInlineLocalsSingledOut(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": "variable \"env\" {\n  type = string\n}\nlocals {\n  p = \"app\"\n" +
			"  a = { dev = 1, prod = 2 }\n  b = { dev = 1, prod = 3 }\n}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod(`lookup(local.a, var.env, 1)`), mod(`lookup(local.b, var.env, 1)`), ""))
	if !slices.ContainsFunc(tr.Cases, func(c Case) bool { return string(c.Inputs["env"].Value) == `"prod"` }) {
		t.Errorf("no case for the key prod: %+v", tr.Cases)
	}
	tr = onlyTrigger(t, runPair(t, mod(`var.env == "${local.p}-prod" ? 2 : 1`), mod(`var.env == "${local.p}-prod" ? 3 : 1`), ""))
	if len(tr.Cases) != 0 || tr.Limit != LimitNoInputStates {
		t.Errorf("a computed comparison got %d cases, limit %q", len(tr.Cases), tr.Limit)
	}
	tr = onlyTrigger(t, runPair(t, mod(`var.env == "${"app"}-prod" ? 2 : 1`), mod(`var.env == "${"app"}-prod" ? 3 : 1`), ""))
	if len(tr.Cases) != 0 {
		t.Errorf("a constant template got %d cases", len(tr.Cases))
	}
}

// A JSON or OpenTofu file may override a local, so the text is not read.
func TestInlineLocalsUnwalked(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": "locals {\n  n = 1\n}\noutput \"o\" {\n  value = " + v + "\n}\n",
			"override.tf.json": `{"locals":{"n":2}}`}
	}
	if tr := onlyTrigger(t, runPair(t, mod(`[local.n]`), mod(`[1]`), "")); str(tr.BaseExpr) != "[local.n]" {
		t.Errorf("base %s", str(tr.BaseExpr))
	}
}

// Each local is resolved once, whatever the fan-out.
func TestInlineLocalsFanOut(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("locals {\n  c0 = var.x\n")
	for i := 1; i <= 8; i++ {
		b.WriteString("  c" + itoa(i) + " = [" + strings.Repeat("local.c"+itoa(i-1)+", ", 60) + "]\n")
	}
	b.WriteString("}\n")
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": varX + b.String() + "output \"o\" {\n  value = " + v + "\n}\n"}
	}
	start := time.Now()
	runPair(t, mod("1"), mod("local.c8"), "")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

// The iterator of a dynamic block may be named local, so a nested one keeps
// its text.
func TestInlineLocalsNotInNestedDynamic(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": "locals {\n  value = []\n}\nresource \"a_b\" \"c\" {\n  dynamic \"origin\" {\n    iterator = local\n    for_each = [[1]]\n" +
			"    content {\n      dynamic \"custom\" {\n        for_each = " + v + "\n        content {}\n      }\n    }\n  }\n}\n"}
	}
	if tr := onlyTrigger(t, runPair(t, mod("local.value"), mod("[]"), "")); str(tr.BaseExpr) != "local.value" {
		t.Errorf("base %s", str(tr.BaseExpr))
	}
}

// A side that reads no local stands beside the other's text with its locals
// in place, so an equal value is seen as equal.
func TestInlinePairOneSide(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = var.x\n}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	for _, p := range [][2]string{{`[local.a]`, `[var.x]`}, {`[var.x]`, `[local.a]`}} {
		if tr := onlyTrigger(t, runPair(t, mod(p[0]), mod(p[1]), "")); str(tr.BaseExpr) != "[var.x]" || str(tr.HeadExpr) != "[var.x]" {
			t.Errorf("%s -> %s", str(tr.BaseExpr), str(tr.HeadExpr))
		}
	}
}

// The for_each of an outer dynamic block reads no iterator, so its locals
// are put in place.
func TestInlineLocalsForEachOnly(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = var.x\n}\nresource \"a_b\" \"c\" {\n  dynamic \"r\" {\n    for_each = " + v + "\n    content {}\n  }\n}\n"}
	}
	if tr := onlyTrigger(t, runPair(t, mod("[local.a]"), mod("[local.a, 1]"), "")); !tr.ForEachOnly || str(tr.HeadExpr) != "[var.x, 1]" {
		t.Errorf("for_each only %v, head %s", tr.ForEachOnly, str(tr.HeadExpr))
	}
}

// A change that only two inputs together show is swept over their
// combinations, or never verified.
func TestInlineLocalsTwoInputs(t *testing.T) {
	t.Parallel()
	const vars = "variable \"env\" {\n  type = string\n}\nvariable \"region\" {\n  type = string\n}\n"
	mod := func(locals, v string) map[string]string {
		return map[string]string{"main.tf": vars + "locals {\n" + locals + "}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	and := "  p = var.env == \"prod\"\n  r = var.region == \"eu\"\n"
	tr := onlyTrigger(t, runPair(t, mod(and, `local.p && local.r ? 2 : 1`), mod(and, `local.p && local.r ? 3 : 1`), ""))
	if len(tr.Cases) > maxSweepCases || !slices.ContainsFunc(tr.Cases, func(c Case) bool {
		return string(c.Inputs["env"].Value) == `"prod"` && string(c.Inputs["region"].Value) == `"eu"`
	}) {
		t.Errorf("no case has both: %d cases (%s)", len(tr.Cases), str(tr.Reason))
	}
	if !slices.ContainsFunc(tr.Cases, func(c Case) bool { return c.Inputs["env"].Unknown }) {
		t.Error("no case has an unknown input")
	}
	table := func(name, n string) string {
		return "  " + name + " = { dev = { eu = 1, us = 1 }, test = { eu = 1, us = 1 }, prod = { eu = " + n + ", us = 1 } }\n"
	}
	maps := table("a", "2") + table("b", "3")
	tr = onlyTrigger(t, runPair(t, mod(maps, `try(local.a[var.env][var.region], 0)`), mod(maps, `try(local.b[var.env][var.region], 0)`), ""))
	if ts := evalTrigger(tr, sameLadder(tr), nil, nil, nil, false); ts.State != StateUnverifiable {
		t.Errorf("a table over the cap is %s", ts.State)
	}
}

// sameLadder is a ladder on which every case of tr has one observation, the
// same at both revisions.
func sameLadder(tr Trigger) *Ladder {
	known, control, fixture := true, "valid", strings.Repeat("a", 64)
	obs := make([]Observation, 0, len(tr.Cases))
	for _, c := range tr.Cases {
		inputs := map[string]json.RawMessage{}
		for name, in := range c.Inputs {
			inputs[name] = raw(in)
		}
		obs = append(obs, Observation{Case: c.ID, Inputs: inputs, Known: &known, Value: raw(1)})
	}
	return &Ladder{Coverage: Coverage{Class: "none"}, Runs: []LadderRun{{TriggerID: tr.ID, Level: LevelL1, State: "ran",
		Control: &control, FixtureSHA256: &fixture, Observations: &Observations{Base: obs, Head: obs}}}}
}

// A sweep that shows no difference proves nothing about two texts that
// differ once their locals are in place; two equal texts it verifies, and so
// it does a text that reads no local, as before.
func TestInlinedSameSweepNeverVerifies(t *testing.T) {
	t.Parallel()
	mod := func(typ, locals, v string) map[string]string {
		return map[string]string{"main.tf": "variable \"x\" {\n  type = " + typ + "\n}\nlocals {\n" + locals + "}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	for name, tc := range map[string]struct{ typ, locals, base, head, want string }{
		"past a limit":      {"number", "  a = 10\n", `var.x > local.a ? "a" : "b"`, `var.x > local.a ? "c" : "b"`, StateUnverifiable},
		"between limits":    {"number", "  a = 5\n  b = 9\n", `var.x > local.a && var.x < local.b ? 1 : 2`, `var.x > local.a && var.x < local.b ? 3 : 2`, StateUnverifiable},
		"a key of an input": {"map(string)", "  a = \"team\"\n", `lookup(var.x, local.a, "")`, `lookup(var.x, "owner", "")`, StateUnverifiable},
		"an attribute":      {"object({ a = string, b = string })", "  a = var.x\n", `local.a.a`, `local.a.b`, StateUnverifiable},
		"two elements":      {"list(string)", "  a = \"p\"\n", `contains(var.x, local.a) && contains(var.x, "q") ? 1 : 2`, `contains(var.x, local.a) && contains(var.x, "q") ? 3 : 2`, StateUnverifiable},
		"a suffix":          {"string", "  a = \".fifo\"\n", `endswith(var.x, local.a) && var.x != local.a ? 1 : 2`, `endswith(var.x, local.a) && var.x != local.a ? 3 : 2`, StateUnverifiable},
		"letter case":       {"string", "  a = lower(var.x)\n", `"q-${local.a}"`, `"q-${var.x}"`, StateUnverifiable},
		"a repeated suffix": {"string", "  a = trimsuffix(var.x, \".fifo\")\n", `"${local.a}-q"`, `"${trimsuffix(local.a, ".fifo")}-q"`, StateUnverifiable},
		"a length limit":    {"string", "  a = 63\n", `substr(var.x, 0, local.a)`, `substr(var.x, 0, 80)`, StateUnverifiable},
		"equal texts":       {"string", "  a = lower(var.x)\n", `[local.a]`, `[lower(var.x)]`, StateVerified},
		"no local":          {"string", "", `[lower(var.x)]`, `[lower(var.x), 1]`, StateVerified},
	} {
		tr := onlyTrigger(t, runPair(t, mod(tc.typ, tc.locals, tc.base), mod(tc.typ, tc.locals, tc.head), ""))
		if len(tr.Cases) == 0 {
			t.Errorf("%s: no cases (%s)", name, str(tr.Reason))
		}
		ts := evalTrigger(tr, sameLadder(tr), nil, nil, nil, false)
		if ts.State != tc.want || ts.Complete == nil || *ts.Complete != (tc.want == StateVerified) {
			t.Errorf("%s: %s (%s), want %s", name, ts.State, ts.Reason, tc.want)
		}
	}
}

// A link beside a native test may stand for it, so its change is no inert one.
func TestNativeTestFileLinked(t *testing.T) {
	t.Parallel()
	mod := func(body string) map[string]string {
		return map[string]string{"main.tf": "locals {\n  a = file(\"${path.module}/f.txt\")\n}\n", "tests/a.tftest.hcl": body, "f.txt": "->tests/a.tftest.hcl"}
	}
	if r := runPairLinks(t, mod("# a\n"), mod("# b\n")); r.Inert {
		t.Error("a linked test file is inert")
	}
}

// Object keys add no state to a text with no local in place, whose
// combinations they could push past the cap.
func TestObjectKeysOnlyInlined(t *testing.T) {
	t.Parallel()
	mod := func(n string) map[string]string {
		return map[string]string{"main.tf": "variable \"x\" {\n  type = string\n}\nvariable \"y\" {\n  type = string\n}\noutput \"o\" {\n" +
			"  value = {\n    result = var.x == \"\" && var.y == \"\" ? " + n + " : 0\n    first = 0\n    second = 0\n    third = 0\n  }\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod("1"), mod("2"), ""))
	if !slices.ContainsFunc(tr.Cases, func(c Case) bool {
		return string(c.Inputs["x"].Value) == `""` && string(c.Inputs["y"].Value) == `""`
	}) {
		t.Errorf("no case has both empty: %d cases", len(tr.Cases))
	}
}

// Merging keeps the mark of either trigger.
func TestMergeKeepsInlined(t *testing.T) {
	t.Parallel()
	for _, in := range [][2]bool{{true, false}, {false, true}} {
		a, b := Trigger{Levels: []string{LevelL4}, Inlined: in[0]}, Trigger{Levels: []string{LevelL4}, Inlined: in[1]}
		if m, ok := mergeTwo(a, b); !ok || !m.Inlined {
			t.Errorf("%v: merged %v inlined %v", in, ok, m.Inlined)
		}
	}
}

// A sweep that shows a difference is complete and lists it, so a finding can
// explain it; an incomplete one keeps its own reason.
func TestInlinedDifferenceListed(t *testing.T) {
	t.Parallel()
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": varX + "locals {\n  a = lower(var.x)\n}\noutput \"o\" {\n  value = " + v + "\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod(`[local.a]`), mod(`[local.a, "b"]`), ""))
	l := sameLadder(tr)
	head := slices.Clone(l.Runs[0].Observations.Head)
	head[0].Value = raw(2)
	l.Runs[0].Observations.Head = head
	ts := evalTrigger(tr, l, nil, nil, nil, false)
	if ts.State != StateUnverifiable || ts.Complete == nil || !*ts.Complete || len(ts.Outstanding) != 1 || ts.EvidenceDigest == "" {
		t.Errorf("state %+v", ts)
	}
	// Claims that state both sides of all it shows do not verify it.
	base := tr
	base.ID = "T-001"
	l.Runs[0].TriggerID = base.ID
	known := map[string]json.RawMessage{"x": raw("a")}
	claims := []Claim{{ClaimID: "C-1", PredicateType: PredExprEquals, Node: base.ID, Revision: "base", Inputs: known, Expected: raw(1)},
		{ClaimID: "C-2", PredicateType: PredExprEquals, Node: base.ID, Revision: "head", Inputs: known, Expected: raw(2)}}
	ev := Evaluate(&Report{Triggers: []Trigger{base}}, l, claims, nil)
	if ts := ev.Triggers[0]; ts.State != StateUnverifiable || len(ts.Outstanding) != 0 || ts.Reason != reasonInlined || *ts.Complete {
		t.Errorf("explained: %+v, claims %+v", ts, ev.Claims)
	}
	base.Inlined = false
	if ts := Evaluate(&Report{Triggers: []Trigger{base}}, l, claims, nil).Triggers[0]; ts.State != StateVerified {
		t.Errorf("not inlined: %s", ts.State)
	}
	l.Runs[0].TriggerID = tr.ID
	l.Runs[0].Observations.Head = head[1:]
	if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.Reason == reasonInlined {
		t.Errorf("a missing case reads as no difference")
	}
}
