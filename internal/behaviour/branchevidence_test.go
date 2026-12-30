package behaviour

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/tffunc"
)

const evidenceVars = "variable \"a\" {\n  type = any\n}\nvariable \"b\" {\n  type = any\n}\n"

// evidenceCoverage plans a_b.c with every name the tests use, through a
// module call, and module.x under it.
const evidenceCoverage = `{"class":"complete","examples":[{"dir":"examples/a","head":"planned","base":null,
  "addresses":["module.m.a_b.c","module.m.data.a_b.c","module.m.module.x.a_b.d"],
  "attributes":{"module.m.a_b.c":["n","rule"]},"module_calls":{"m":"."}}]}`

// evidenceState runs one change of main.tf and returns the L4 trigger at
// attr, "" for the block as a whole, and whether the plan covers it: other
// levels it selects, for want of a schema, have no say here.
func evidence(t *testing.T, base, head, attr string) (tr Trigger, ok bool, why string) {
	t.Helper()
	tree := func(body string) map[string]string {
		return map[string]string{"variables.tf": evidenceVars, "main.tf": body}
	}
	r := runPair(t, tree(base), tree(head), "")
	i := slices.IndexFunc(r.Triggers, func(tr Trigger) bool {
		return deref(tr.Attribute) == attr && slices.Contains(tr.Levels, LevelL4)
	})
	if i < 0 {
		t.Fatalf("no L4 trigger at %q: %s", attr, mustJSON(t, r))
	}
	ok, why, _ = covered(r.Triggers[i], ladder(t, "", evidenceCoverage))
	return r.Triggers[i], ok, why
}

func checkEvidence(t *testing.T, tr Trigger, ok bool, why, reason string) {
	t.Helper()
	if ok != (reason == "") || !ok && why != reason {
		t.Errorf("covered %v (%s), want reason %q\n%s", ok, why, reason, mustJSON(t, tr))
	}
}

// TestBranchEvidence: a planned value covers a changed argument only when
// the plan cannot have left the changed part out.
func TestBranchEvidence(t *testing.T) {
	t.Parallel()
	locals := "locals {\n  plain = var.b\n  either = try(var.b, 1)\n  deep = local.either\n  loop = local.loop\n  name = \"ex-${basename(path.cwd)}\"\n  flat = { x = var.a }\n  table = { x = try(var.a, 1), y = 2 }\n}\n"
	cases := []struct{ name, base, head, reason string }{
		{"no branch", `var.a`, `var.b`, ""},
		{"a fallback changed", `try(var.a.x, "a")`, `try(var.a.x, "b")`, reasonBranch},
		{"the first argument of try changed", `try(var.a.x, "a")`, `try(var.a.y, "a")`, reasonBranch},
		{"a fallback added", `var.a`, `lookup(var.b, "x", null)`, reasonBranch},
		{"a fallback removed", `coalesce(var.a, var.b)`, `var.a.x`, reasonBranch},
		{"a branch replaces a part", `[var.a]`, `[try(var.a, 1)]`, reasonBranch},
		{"a side of an inner conditional", `[var.a ? 1 : 2]`, `[var.a ? 1 : 3]`, reasonBranch},
		{"beside an unchanged branch", `merge(try(var.a, {}), { x = 1 })`, `merge(try(var.a, {}), { x = 2 })`, ""},
		{"a part added beside an unchanged branch", `merge(var.a, try(var.b, {}))`, `merge(var.a, { x = 1 }, try(var.b, {}))`, ""},
		{"a branch added beside an unchanged one", `merge(var.a, try(var.b, {}))`, `merge(var.a, try(var.a, {}), try(var.b, {}))`, reasonBranch},
		{"a second part of an unchanged call with a branch in it", `upper(try(var.a, "x"))`, `upper(try(var.a, "y"))`, reasonBranch},
		{"another function around a branch", `upper(try(var.a, "x"))`, `format("%s", try(var.a, "x"))`, reasonBranch},
		{"beside an unchanged branch in a template", `"${try(var.a, "x")}-a"`, `"${try(var.a, "x")}-b"`, ""},
		{"a directive in a template", `"a%{if var.a}b%{endif}"`, `"a%{if var.a}c%{endif}"`, reasonBranch},
		{"a for expression", `[var.a]`, `[for x in var.a : x.id]`, reasonBranch},
		{"a splat", `[var.a]`, `var.a[*].id`, reasonBranch},
		{"an index into a tuple", `var.a`, `[var.a, var.b][0]`, reasonBranch},
		{"an index into a variable", `var.a`, `var.a[0]`, reasonBranch},
		{"a string index into a variable", `var.a`, `var.a["k"]`, reasonBranch},
		{"a variable index into a tuple", `var.a`, `[var.a, var.b][var.a]`, reasonBranch},
		{"a variable index into a local", `var.a`, `local.plain[var.a]`, reasonBranch},
		{"an index into a call", `var.a`, `split(",", var.a)[0]`, reasonBranch},
		{"an index into a converted map", `var.a`, `tomap({ x = var.a, y = var.b })[var.a]`, reasonBranch},
		{"a constant index into a local", `var.a`, `local.table["x"]`, reasonBranch},
		{"an attribute of a local", `var.a`, `local.flat.x`, reasonBranch},
		{"try in the core namespace", `core::try(var.a.x, "a")`, `core::try(var.a.x, "b")`, reasonBranch},
		{"lookup in the core namespace", `[var.a]`, `[core::lookup(var.a, "x", 1)]`, reasonBranch},
		{"a plain function in the core namespace", `core::upper(var.a)`, `core::upper(var.b)`, ""},
		{"one function with and without the namespace", `upper(var.a)`, `core::upper(var.b)`, ""},
		{"the name of an example behind a local", `var.a`, `local.name`, ""},
		{"a provider function", `[var.a]`, `[provider::x::upper(var.a)]`, reasonBranch},
		{"a function that picks an argument", `[var.a]`, `[min(var.a, var.b)]`, reasonBranch},
		{"an unknown function", `[var.a]`, `[nothing(var.a)]`, reasonBranch},
		{"an expanded last argument", `concat(var.a, var.b)`, `concat(var.a...)`, reasonBranch},
		{"comment text in a directive", `"p%{ if var.a }#old%{ endif }"`, `"p%{ if var.a }#new%{ endif }"`, reasonBranch},
		{"comment text in a loop directive", `"p%{ for x in var.a }//old%{ endfor }"`, `"p%{ for x in var.a }//new%{ endfor }"`, reasonBranch},
		{"text beside a for directive", `"p%{ for x in var.a }x%{ endfor }"`, `"q%{ for x in var.a }x%{ endfor }"`, reasonBranch},
		{"a branch as an object value", `{ x = var.a }`, `{ x = try(var.a, 1) }`, reasonBranch},
		{"a branch in a template of one part", `"${var.a}"`, `"${try(var.a, 1)}"`, reasonBranch},
		{"a branch under a negation", `!var.a`, `!try(var.a, true)`, reasonBranch},
		{"the core namespace twice", `[var.a]`, `[core::core::upper(var.a)]`, reasonBranch},
		{"a part with a branch removed", `[var.a, try(var.b, 1)]`, `[var.a]`, reasonBranch},
		{"an index replaced by a reference", `var.a[0]`, `var.b`, reasonBranch},
		{"text made an interpolation", `"${var.a}try(var.b.x, 1)"`, `"${var.a}${try(var.b.x, 1)}"`, reasonBranch},
		{"an interpolation made text", `"${var.a}${try(var.b.x, 1)}"`, `"${var.a}try(var.b.x, 1)"`, reasonBranch},
		{"a reference made an interpolation", `"${var.a}var.b"`, `"${var.a}${var.b}"`, ""},
		{"text beside a directive", `"p%{ if var.a }x%{ endif }"`, `"q%{ if var.a }x%{ endif }"`, reasonBranch},
		{"comment text in a template", `"${var.a}#old"`, `"${var.a}#new"`, ""},
		{"a call in a template", `"${upper(var.a)}-x"`, `"${upper(var.b)}-x"`, ""},
		{"a template of one part", `"${var.a}"`, `"${var.b}"`, ""},
		{"an unchanged branch laid out anew", `[try(var.a, 1), 1]`, `[try(var.a,  1), 2]`, reasonBranch},
		{"an object value", `{ x = var.a, y = try(var.b, 1) }`, `{ x = var.b, y = try(var.b, 1) }`, ""},
		{"an object key", `{ x = var.a }`, `{ y = var.a }`, ""},
		{"a computed object key", `{ (var.a) = 1 }`, `{ (var.b) = 1 }`, reasonBranch},
		{"negation", `!var.a`, `!var.b`, ""},
		{"a comparison", `var.a == 1`, `var.a == 2`, ""},
		{"another operator", `var.a + try(var.b, 1)`, `var.a - try(var.b, 1)`, reasonBranch},
		{"a logical operator", `[var.a]`, `[var.a || var.b]`, reasonBranch},
		{"one side of a logical operator", `[var.a || var.b.x]`, `[var.a || var.b.y]`, reasonBranch},
		{"another side of an arithmetic operator", `var.a + 1`, `var.a + 2`, ""},
		{"a plain local", `var.a`, `local.plain`, ""},
		{"a branch behind locals", `var.a`, `local.deep`, reasonBranch},
		{"a local in a cycle", `var.a`, `local.loop`, reasonBranch},
		{"a missing local", `var.a`, `local.none`, reasonBranch},
		{"an added argument with no branch", ``, `var.b`, ""},
		{"an added argument with a branch", ``, `coalesce(var.a, var.b)`, reasonBranch},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			body := func(e string) string {
				if e != "" {
					e = "  n = " + e + "\n"
				}
				return locals + "resource \"a_b\" \"c\" {\n  k = 1\n" + e + "}\n"
			}
			tr, ok, why := evidence(t, body(c.base), body(c.head), "n")
			checkEvidence(t, tr, ok, why, c.reason)
		})
	}
	t.Run("a local beside a JSON file", func(t *testing.T) {
		t.Parallel()
		tree := func(e string) map[string]string {
			return map[string]string{"variables.tf": evidenceVars, "x.tf.json": "{}", "main.tf": locals + "resource \"a_b\" \"c\" {\n  n = " + e + "\n}\n"}
		}
		tr := find(t, runPair(t, tree("var.a"), tree("local.plain"), ""), "main.tf", "a_b.c", "n")
		if !strings.Contains(deref(tr.Reason), reasonBranch) {
			t.Errorf("got %s", mustJSON(t, tr))
		}
	})
}

// TestEagerFuncs: no function that returns one of its arguments or elements,
// or that reads a template, is on the list.
func TestEagerFuncs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"try", "can", "coalesce", "coalescelist", "lookup", "element", "one", "slice", "min", "max", "index", "contains",
		"matchkeys", "chunklist", "alltrue", "anytrue", "regex", "regexall", "templatefile", "templatestring", "file", "nonsensitive", "convert"} {
		if eagerFuncs[name] {
			t.Errorf("%s is listed", name)
		}
	}
	for name := range eagerFuncs {
		if !tffunc.Set()[name] {
			t.Errorf("%s is no function of Terraform", name)
		}
	}
}

// TestBlockArgumentEvidence: the name of a planned block shows neither that
// an argument of it had a value nor that one is gone.
func TestBlockArgumentEvidence(t *testing.T) {
	t.Parallel()
	static := func(body string) string { return "  rule {\n    k = 1\n" + body + "  }\n" }
	dyn := func(each, body string) string {
		return "  dynamic \"rule\" {\n    for_each = " + each + "\n    content {\n      k = 1\n" + body + "    }\n  }\n"
	}
	arg := func(e string) string { return "      x = " + e + "\n" }
	inner := "      dynamic \"in\" {\n        for_each = var.b\n        content {}\n      }\n"
	cases := []struct{ name, base, head, attr, reason string }{
		{"static, may be null", static(""), static(arg("var.b")), "rule.x", reasonBlockArg},
		{"static, never null", static(""), static(arg(`"b"`)), "rule.x", ""},
		{"static, null", static(arg("1")), static(arg("null")), "rule.x", reasonBlockArg},
		{"static, removed", static(arg("1")), static(""), "rule.x", reasonBlockArg},
		{"static, a branch", static(arg("[1]")), static(arg("[try(var.a, 1)]")), "rule.x", reasonBranch},
		{"dynamic, may be null", dyn("var.a", ""), dyn("var.a", arg("rule.value.x")), "dynamic.rule", reasonBlockArg},
		{"dynamic, never null", dyn("var.a", arg("1")), dyn("var.a", arg("2")), "dynamic.rule", ""},
		{"dynamic, removed", dyn("var.a", arg("1")), dyn("var.a", ""), "dynamic.rule", reasonBlockArg},
		{"dynamic, a branch", dyn("var.a", arg("[1]")), dyn("var.a", arg("[try(rule.value.x, 1)]")), "dynamic.rule", reasonBranch},
		{"dynamic, a branch in a static block of the content", dyn("var.a", "      in {\n        x = [1]\n      }\n"),
			dyn("var.a", "      in {\n        x = [try(rule.value.x, 1)]\n      }\n"), "dynamic.rule", reasonBranch},
		{"dynamic, another label on a static block of the content", dyn("var.a", "      in \"l\" {\n      }\n"), dyn("var.a", "      in \"m\" {\n      }\n"), "dynamic.rule", reasonBlock},
		{"added, an empty object on the other side", "", dyn("var.a != null ? { x = var.a } : {}", arg("1")), "dynamic.rule", ""},
		{"added, an object on both sides", "", dyn("var.a != null ? { x = var.a } : { y = 1 }", arg("1")), "dynamic.rule", reasonBranch},
		{"for_each made a conditional", dyn("var.a", arg("1")), dyn("var.a != null ? [var.a] : []", arg("2")), "dynamic.rule", ""},
		{"dynamic, a static block added to the content", dyn("var.a", ""), dyn("var.a", "      in {\n      }\n"), "dynamic.rule", reasonBlock},
		{"dynamic, a static block of the content in place of another", dyn("var.a", "      in {\n      }\n"), dyn("var.a", "      out {\n      }\n"), "dynamic.rule", reasonBlock},
		{"for_each and content", dyn("var.a", arg("1")), dyn("var.b", arg("2")), "dynamic.rule", ""},
		{"for_each beside an unchanged branch, and content", dyn("merge(try(var.a, {}), { x = 1 })", arg("1")), dyn("merge(try(var.a, {}), { x = 2 })", arg("2")), "dynamic.rule", ""},
		{"added, the for_each made it", "", dyn("var.a != null ? [var.a] : []", arg("rule.value.x")), "dynamic.rule", ""},
		{"added, a branch in the content", "", dyn("var.a", arg("try(rule.value.x, null)")), "dynamic.rule", reasonBranch},
		{"added, a branch in the made side", "", dyn("var.a != null ? try([var.a.x], [1]) : []", arg("1")), "dynamic.rule", reasonBranch},
		{"added, both sides make one", "", dyn("var.a != null ? [var.a] : [1]", arg("1")), "dynamic.rule", reasonBranch},
		{"a core lookup in the content, beside an unchanged inner block", dyn("var.a", arg("[1]")+inner), dyn("var.a", arg("[core::lookup(rule.value, \"x\", 1)]")+inner), "dynamic.rule", reasonBlock},
		{"a literal beside an unchanged inner block", dyn("var.a", arg("1")+inner), dyn("var.a", arg("2")+inner), "dynamic.rule", reasonBlock},
		{"for_each and content, the old one had a branch", dyn("try(var.a, [])", arg("1")), dyn("var.a != null ? [var.a] : []", arg("2")), "dynamic.rule", reasonBranch},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			body := func(b string) string { return "resource \"a_b\" \"c\" {\n" + b + "}\n" }
			tr, ok, why := evidence(t, body(c.base), body(c.head), c.attr)
			checkEvidence(t, tr, ok, why, c.reason)
		})
	}
}

// TestWholeBlockEvidence: a planned address covers a resource or data source
// the change adds only when no part of it can be left out of the plan.
func TestWholeBlockEvidence(t *testing.T) {
	t.Parallel()
	locals := "locals {\n  make = var.a && var.b\n  both = local.make && var.b\n  table = { x = var.a }\n  either = var.a || var.b\n  loop = local.loop && var.a\n}\n"
	source := "  source {\n    content = \"x\"\n  }\n"
	cases := []struct{ name, block, reason string }{
		{"plain", "  n = var.a\n" + source, ""},
		{"a dynamic block that made nothing, beside a static one", source + "  dynamic \"source\" {\n    for_each = var.a\n    content {\n      content = var.a[99]\n    }\n  }\n",
			reasonWhole + "it holds a dynamic block source"},
		{"a dynamic block inside a block", "  outer {\n    dynamic \"in\" {\n      for_each = var.a\n      content {}\n    }\n  }\n", reasonWhole + "it holds a dynamic block in"},
		{"a label that is no name", "  dynamic \"a; b\" {\n    for_each = var.a\n    content {}\n  }\n", reasonWhole + "it holds a dynamic block with another name"},
		{"a branch in an argument", "  n = try(var.a, var.b)\n", reasonWhole + "the argument n is not always evaluated"},
		{"a branch in an argument of a block", "  outer {\n    x = var.a ? 1 : 2\n  }\n", reasonWhole + "the argument x is not always evaluated"},
		{"a core function that picks", "  n = core::coalesce(var.a, var.b)\n", reasonWhole + "the argument n is not always evaluated"},
		{"an index", "  n = var.a[0]\n", reasonWhole + "the argument n is not always evaluated"},
		{"a provisioner", "  provisioner \"local-exec\" {\n    command = tostring(parseint(var.a, 10))\n  }\n", reasonWhole + "a provisioner block runs at apply"},
		{"a provisioner at destroy", "  provisioner \"local-exec\" {\n    when    = destroy\n    command = \"a\"\n  }\n", reasonWhole + "a provisioner block runs at apply"},
		{"a connection", "  connection {\n    host = var.a\n  }\n", reasonWhole + "a connection block runs at apply"},
		{"a block of the provider named connection", "  outer {\n    connection {\n      host = var.a\n    }\n  }\n", ""},
		{"a lifecycle with arguments", "  lifecycle {\n    create_before_destroy = true\n    ignore_changes        = [n]\n  }\n", ""},
		{"a precondition", "  lifecycle {\n    precondition {\n      condition     = var.a\n      error_message = \"a\"\n    }\n  }\n", reasonWhole + "lifecycle block precondition can run at apply"},
		{"a postcondition", "  lifecycle {\n    postcondition {\n      condition     = self.n == 1\n      error_message = \"a\"\n    }\n  }\n", reasonWhole + "lifecycle block postcondition can run at apply"},
		{"timeouts", "  timeouts {\n    create = var.a\n  }\n", ""},
		{"timeouts with a branch", "  timeouts {\n    create = try(var.a.create, null)\n  }\n", reasonWhole + "the argument create is not always evaluated"},
		{"a dynamic timeouts block", "  dynamic \"timeouts\" {\n    for_each = var.a\n    content {}\n  }\n", reasonWhole + "it holds a dynamic block timeouts"},
		{"a block with labels", "  outer \"l\" {\n    x = var.a\n  }\n", ""},
		{"count made it, a local in both conditions", "  count = local.make && local.both ? 1 : 0\n", ""},
		{"count with no branch", "  count = 1\n", ""},
		{"count made it", "  count = var.a && var.b != null ? 1 : 0\n", ""},
		{"count made it, behind a local", "  count = local.make ? 1 : 0\n", ""},
		{"count made it, the other side", "  count = var.a ? 0 : 1\n", ""},
		{"count, the other side of a chain", "  count = var.a && var.b ? 0 : 1\n", reasonWhole + "the argument count is not always evaluated"},
		{"count, an attribute of a local", "  count = local.table.x ? 1 : 0\n", reasonWhole + "the argument count is not always evaluated"},
		{"count, either condition", "  count = local.either ? 1 : 0\n", reasonWhole + "the argument count is not always evaluated"},
		{"count, a local in a cycle", "  count = local.loop ? 1 : 0\n", reasonWhole + "the argument count is not always evaluated"},
		{"count, both sides make one", "  count = var.a ? 1 : 2\n", reasonWhole + "the argument count is not always evaluated"},
		{"count, a branch in the made side", "  count = var.a ? length(try(var.b, [])) : 0\n", reasonWhole + "the argument count is not always evaluated"},
		{"for_each over a for expression", "  for_each = { for k, v in var.a : k => v if v.on }\n", reasonWhole + "the argument for_each is not always evaluated"},
		{"count inside a block is no gate", "  outer {\n    count = var.a ? 1 : 0\n  }\n", reasonWhole + "the argument count is not always evaluated"},
	}
	for _, c := range cases {
		for _, kind := range []string{"resource", "data"} {
			t.Run(kind+" "+c.name, func(t *testing.T) {
				t.Parallel()
				tr, ok, why := evidence(t, locals, locals+kind+" \"a_b\" \"c\" {\n"+c.block+"}\n", "")
				checkEvidence(t, tr, ok, why, c.reason)
			})
		}
	}
}

// TestAddedModuleCallEvidence: a call the change adds to a module takes the
// inputs of callers no example stands for, so no plan covers it; one in the
// example's own directory is covered like a resource.
func TestAddedModuleCallEvidence(t *testing.T) {
	t.Parallel()
	call := func(arg string) string { return "module \"x\" {\n  source = \"./x\"\n  n      = " + arg + "\n}\n" }
	tr, ok, why := evidence(t, "", call("var.a"), "")
	checkEvidence(t, tr, ok, why, "module.m.module.x.a_b.d is planned in examples/a, but a plan shows no module call argument")
	cov := `{"class":"complete","examples":[{"dir":"examples/a","head":"planned","base":null,"addresses":["module.x.a_b.d"],"attributes":{},"module_calls":{}}]}`
	for arg, reason := range map[string]string{"var.a": "", "try(var.a, 1)": reasonWhole + "the argument n is not always evaluated"} {
		tree := func(body string) map[string]string {
			return map[string]string{"examples/a/variables.tf": evidenceVars, "examples/a/main.tf": body}
		}
		r := runPair(t, tree(""), tree(call(arg)), "")
		tr := find(t, r, "examples/a/main.tf", "module.x", "")
		ok, why, _ := covered(tr, ladder(t, "", cov))
		checkEvidence(t, tr, ok, why, reason)
	}
}

// TestSharedLocalsAreLinear: a local two conditions share is decided once.
func TestSharedLocalsAreLinear(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("locals {\n  c0 = var.a\n")
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&b, "  c%d = local.c%d && local.c%d\n", i, i-1, i-1)
	}
	b.WriteString("}\n")
	tr, ok, why := evidence(t, b.String(), b.String()+"resource \"a_b\" \"c\" {\n  count = local.c60 ? 1 : 0\n}\n", "")
	checkEvidence(t, tr, ok, why, "")
}
