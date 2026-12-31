package behaviour

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const evidenceVars = "variable \"a\" {\n  type = any\n}\nvariable \"b\" {\n  type = any\n}\nvariable \"old\" {\n  default = null\n}\n"

// Only "fa" completes the first template to false. Only "f" completes the second.
const boolBefore = `"${var.a}lse"`
const boolAfter = `"${var.a}alse"` //nolint:misspell // Intentional suffix of "false".

// addedVars are the variables the head of evidence adds.
const addedVars = `
variable "unset" { default = null }
variable "word" {
  type    = string
  default = "a"
}
variable "one" { default = 1 }
variable "text_one" {
  type    = number
  default = "1"
}
variable "off" {
  type    = bool
  default = false
}
variable "on" {
  type    = bool
  default = true
}
variable "none" {
  type    = list(string)
  default = []
}
variable "some" { default = [1] }
variable "shaped" {
  type    = object({ x = optional(string, "a") })
  default = {}
}
variable "required" {}
`

// evidenceCoverage plans a_b.c with every name the tests use, through a
// module call, and module.x under it.
const evidenceCoverage = `{"class":"complete","examples":[{"dir":"examples/a","head":"planned","base":null,
  "addresses":["module.m.a_b.c","module.m.data.a_b.c","module.m.module.x.a_b.d"],
  "attributes":{"module.m.a_b.c":["n","rule","local"]},"module_calls":{"m":"."}}]}`

// evidenceState runs one change of main.tf and returns the L4 trigger at
// attr, "" for the block as a whole, and whether the plan covers it: other
// levels it selects, for want of a schema, have no say here.
func evidence(t *testing.T, base, head, attr string) (tr Trigger, ok bool, why string) {
	t.Helper()
	tree := func(body string) map[string]string {
		return map[string]string{"variables.tf": evidenceVars, "main.tf": body}
	}
	after := tree(head)
	after["added.tf"] = addedVars
	r := runPair(t, tree(base), after, "")
	i := slices.IndexFunc(r.Triggers, func(tr Trigger) bool {
		return tr.File == "main.tf" && deref(tr.Attribute) == attr && slices.Contains(tr.Levels, LevelL4)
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
	locals := "locals {\n  plain = var.b\n  either = try(var.b, 1)\n  deep = local.either\n  loop = local.loop\n  name = \"ex-${basename(path.cwd)}\"\n  flat = { x = var.a }\n  count = length([var.b])\n  empty = \"\"\n  word = \"a\"\n  also = local.word\n  fresh = var.word\n  table = { x = try(var.a, 1), y = 2 }\n}\n"
	cases := []struct{ name, base, head, reason string }{
		{"no branch", `var.a`, `var.b`, reasonNotShown},
		{"a fallback changed", `try(var.a.x, "a")`, `try(var.a.x, "b")`, reasonNotShown},
		{"the first argument of try changed", `try(var.a.x, "a")`, `try(var.a.y, "a")`, reasonNotShown},
		{"a fallback added", `var.a`, `lookup(var.b, "x", null)`, reasonNotShown},
		{"a fallback removed", `coalesce(var.a, var.b)`, `var.a.x`, reasonNotShown},
		{"a branch replaces a part", `[var.a]`, `[try(var.a, 1)]`, reasonNotShown},
		{"a side of an inner conditional", `[var.a ? 1 : 2]`, `[var.a ? 1 : 3]`, reasonNotShown},
		{"beside an unchanged branch", `merge(try(var.a, {}), { x = 1 })`, `merge(try(var.a, {}), { x = 2 })`, reasonNotShown},
		{"a part added beside an unchanged branch", `merge(var.a, try(var.b, {}))`, `merge(var.a, { x = 1 }, try(var.b, {}))`, reasonNotShown},
		{"a branch added beside an unchanged one", `merge(var.a, try(var.b, {}))`, `merge(var.a, try(var.a, {}), try(var.b, {}))`, reasonNotShown},
		{"a second part of an unchanged call with a branch in it", `upper(try(var.a, "x"))`, `upper(try(var.a, "y"))`, reasonNotShown},
		{"another function around a branch", `upper(try(var.a, "x"))`, `format("%s", try(var.a, "x"))`, reasonNotShown},
		{"beside an unchanged branch in a template", `"${try(var.a, "x")}-a"`, `"${try(var.a, "x")}-b"`, reasonNotShown},
		{"a directive in a template", `"a%{if var.a}b%{endif}"`, `"a%{if var.a}c%{endif}"`, reasonNotShown},
		{"a for expression", `[var.a]`, `[for x in var.a : x.id]`, reasonNotShown},
		{"a splat", `[var.a]`, `var.a[*].id`, reasonNotShown},
		{"an index into a tuple", `var.a`, `[var.a, var.b][0]`, reasonNotShown},
		{"an index into a variable", `var.a`, `var.a[0]`, reasonNotShown},
		{"a string index into a variable", `var.a`, `var.a["k"]`, reasonNotShown},
		{"a variable index into a tuple", `var.a`, `[var.a, var.b][var.a]`, reasonNotShown},
		{"a variable index into a local", `var.a`, `local.plain[var.a]`, reasonNotShown},
		{"an index into a call", `var.a`, `split(",", var.a)[0]`, reasonNotShown},
		{"an index into a converted map", `var.a`, `tomap({ x = var.a, y = var.b })[var.a]`, reasonNotShown},
		{"a constant index into a local", `var.a`, `local.table["x"]`, reasonNotShown},
		{"an attribute of a local", `var.a`, `local.flat.x`, reasonNotShown},
		{"try in the core namespace", `core::try(var.a.x, "a")`, `core::try(var.a.x, "b")`, reasonNotShown},
		{"lookup in the core namespace", `[var.a]`, `[core::lookup(var.a, "x", 1)]`, reasonNotShown},
		{"a plain function in the core namespace", `core::upper(var.a)`, `core::upper(var.b)`, reasonNotShown},
		{"one function with and without the namespace", `upper(var.a)`, `core::upper(var.b)`, reasonNotShown},
		{"the name of an example behind a local", `var.a`, `local.name`, reasonNotShown},
		{"a provider function", `[var.a]`, `[provider::x::upper(var.a)]`, reasonNotShown},
		{"a function that picks an argument", `[var.a]`, `[min(var.a, var.b)]`, reasonNotShown},
		{"an unknown function", `[var.a]`, `[nothing(var.a)]`, reasonNotShown},
		{"an expanded last argument", `concat(var.a, var.b)`, `concat(var.a...)`, reasonNotShown},
		{"comment text in a directive", `"p%{ if var.a }#old%{ endif }"`, `"p%{ if var.a }#new%{ endif }"`, reasonNotShown},
		{"comment text in a loop directive", `"p%{ for x in var.a }//old%{ endfor }"`, `"p%{ for x in var.a }//new%{ endfor }"`, reasonNotShown},
		{"text beside a for directive", `"p%{ for x in var.a }x%{ endfor }"`, `"q%{ for x in var.a }x%{ endfor }"`, reasonNotShown},
		{"a branch as an object value", `{ x = var.a }`, `{ x = try(var.a, 1) }`, reasonNotShown},
		{"a branch in a template of one part", `"${var.a}"`, `"${try(var.a, 1)}"`, reasonNotShown},
		{"a branch under a negation", `!var.a`, `!try(var.a, true)`, reasonNotShown},
		{"the core namespace twice", `[var.a]`, `[core::core::upper(var.a)]`, reasonNotShown},
		{"a part with a branch removed", `[var.a, try(var.b, 1)]`, `[var.a]`, reasonNotShown},
		{"an index replaced by a reference", `var.a[0]`, `var.b`, reasonNotShown},
		{"text made an interpolation", `"${var.a}try(var.b.x, 1)"`, `"${var.a}${try(var.b.x, 1)}"`, reasonNotShown},
		{"an interpolation made text", `"${var.a}${try(var.b.x, 1)}"`, `"${var.a}try(var.b.x, 1)"`, reasonNotShown},
		{"a reference made an interpolation", `"${var.a}var.b"`, `"${var.a}${var.b}"`, reasonNotShown},
		{"text beside a directive", `"p%{ if var.a }x%{ endif }"`, `"q%{ if var.a }x%{ endif }"`, reasonNotShown},
		{"comment text in a template", `"${var.a}#old"`, `"${var.a}#new"`, reasonNotShown},
		{"a call in a template", `"${upper(var.a)}-x"`, `"${upper(var.b)}-x"`, reasonNotShown},
		{"a template of one part", `"${var.a}"`, `"${var.b}"`, reasonNotShown},
		{"an unchanged branch laid out anew", `[try(var.a, 1), 1]`, `[try(var.a,  1), 2]`, reasonNotShown},
		{"an object value", `{ x = var.a, y = try(var.b, 1) }`, `{ x = var.b, y = try(var.b, 1) }`, reasonNotShown},
		{"an object key", `{ x = var.a }`, `{ y = var.a }`, reasonNotShown},
		{"a computed object key", `{ (var.a) = 1 }`, `{ (var.b) = 1 }`, reasonNotShown},
		{"negation", `!var.a`, `!var.b`, reasonNotShown},
		{"a comparison", `var.a == 1`, `var.a == 2`, reasonNotShown},
		{"another operator", `var.a + try(var.b, 1)`, `var.a - try(var.b, 1)`, reasonNotShown},
		{"a logical operator", `[var.a]`, `[var.a || var.b]`, reasonNotShown},
		{"one side of a logical operator", `[var.a || var.b.x]`, `[var.a || var.b.y]`, reasonNotShown},
		{"another side of an arithmetic operator", `var.a + 1`, `var.a + 2`, reasonNotShown},
		{"a plain local", `var.a`, `local.plain`, reasonNotShown},
		{"a branch behind locals", `var.a`, `local.deep`, reasonNotShown},
		{"a local in a cycle", `var.a`, `local.loop`, reasonNotShown},
		{"a missing local", `var.a`, `local.none`, reasonNotShown},
		// Evaluated and dropped: the value of each head holds nothing of var.b,
		// or need not.
		{"a name an example has no underscore in", `replace(var.a, "_", "-")`, `replace(var.a, "_", "")`, reasonNotShown},
		{"dropped by keys", `keys({ k = var.a })`, `keys({ k = var.b })`, reasonNotShown},
		{"dropped by length", `length([var.a])`, `length([var.b])`, reasonNotShown},
		{"dropped by replace", `replace("hello", "_", var.a)`, `replace("hello", "_", var.b)`, reasonNotShown},
		{"dropped by compact", `compact(["keep", var.a])`, `compact(["keep", var.b])`, reasonNotShown},
		{"dropped by substr", `substr(var.a, 0, 0)`, `substr(var.b, 0, 0)`, reasonNotShown},
		{"dropped by trimprefix", `trimprefix("hello", var.a)`, `trimprefix("hello", var.b)`, reasonNotShown},
		{"dropped by zipmap", `zipmap(["a", "a"], [var.a, "z"])`, `zipmap(["a", "a"], [var.b, "z"])`, reasonNotShown},
		{"dropped by zero", `0 * var.a`, `0 * var.b`, reasonNotShown},
		{"dropped by a repeated key", `{ a = var.a, a = "z" }`, `{ a = var.b, a = "z" }`, reasonNotShown},
		{"dropped by a repeated key, one quoted", `{ a = var.a, "a" = "z" }`, `{ a = var.b, "a" = "z" }`, reasonNotShown},
		{"dropped by a later map", `merge({ a = var.a }, { a = "z" })`, `merge({ a = var.b }, { a = "z" })`, reasonNotShown},
		{"dropped as a part of an object", `{ a = 1 }`, `{ a = length([var.b]) }`, reasonNotShown},
		{"dropped behind a local", `var.a`, `local.count`, reasonNotShown},
		{"dropped in a removed element", `[1, length([var.b])]`, `[1]`, reasonNotShown},
		{"dropped in an added element", `[var.a]`, `[var.a, length([var.b])]`, reasonNotShown},
		{"another form around an unchanged branch", `[try(var.a, 1)]`, `"${try(var.a, 1)}"`, reasonNotShown},
		{"a function that keeps every value", `concat([var.a], [1])`, `concat([var.b], [1])`, reasonNotShown},
		{"an empty string in place of an input", `"${var.a}"`, `""`, reasonNotShown},
		{"an empty string in place of a longer template", `"${var.a}-x"`, `""`, reasonNotShown},
		{"an empty string in place of an element", `[var.a]`, `[""]`, reasonNotShown},
		{"null in place of an input", `var.a`, `null`, reasonNotShown},
		{"an empty string in place of a literal", `"a"`, `""`, ""},
		{"a string in place of an input", `var.a`, `"a"`, reasonNotShown},
		{"a tuple in a tuple", `[[var.a], 1]`, `[[var.b], 1]`, reasonNotShown},
		{"an object in an object", `{ a = { b = var.a } }`, `{ a = { b = var.b } }`, reasonNotShown},
		{"parentheses", `(var.a)`, `(var.b)`, reasonNotShown},
		{"a whole local of an object", `var.a`, `local.flat`, reasonNotShown},
		{"an added argument with no branch", ``, `var.b`, reasonNotShown},
		// The example passes what the head writes, and plans the same.
		{"false in place of an input", `var.a`, `false`, reasonNotShown},
		{"zero in place of an input", `var.a`, `0`, reasonNotShown},
		{"an empty list in place of an input", `var.a`, `[]`, reasonNotShown},
		{"an empty map in place of an input", `var.a`, `{}`, reasonNotShown},
		{"its default in place of an input", `var.a`, `"STANDARD"`, reasonNotShown},
		{"an input dropped from the start of a template", `"${var.a}-x"`, `"-x"`, reasonNotShown},
		{"a constant in place of an input in an object", `{ p = var.a }`, `{ p = false }`, reasonNotShown},
		{"a local of an empty string in place of an input", `var.a`, `local.empty`, reasonNotShown},
		{"another input", `var.a`, `var.b`, reasonNotShown},
		{"an input added to a template", `"${var.a}"`, `"${var.a}${var.b}"`, reasonNotShown},
		{"an input dropped from the end of a template", `"x-${var.a}"`, `"x-"`, reasonNotShown},
		{"an input in place of a constant", `"STANDARD"`, `var.a`, reasonNotShown},
		{"an input dropped from a list", `[1, var.a]`, `[1]`, reasonNotShown},
		{"an input dropped from an object", `{ x = 1, y = var.a }`, `{ x = 1 }`, reasonNotShown},
		{"an input added to an object", `{ x = 1 }`, `{ x = 1, y = var.a }`, reasonNotShown},
		{"a value under two keys, one new", `{ x = var.a }`, `{ x = 1, y = var.a }`, reasonNotShown},
		{"a removed input", `var.a`, ``, reasonNotShown},
		{"an attribute of another resource", `a_b.d.id`, `a_b.e.id`, reasonNotShown},
		{"an attribute of a data source for a constant", `"a"`, `data.a_b.d.id`, reasonNotShown},
		{"a path", `"a"`, `path.root`, reasonNotShown},
		{"another constant", `"a"`, `"b"`, ""},
		{"another constant in parentheses", `("a")`, `("b")`, ""},
		{"a constant behind locals", `"b"`, `local.also`, ""},
		{"a constant element beside an input", `[var.a, 1]`, `[var.a, 2]`, reasonNotShown},
		{"a constant element added beside an input", `[var.a]`, `[var.a, "x"]`, reasonNotShown},
		{"a constant element removed beside an input", `["x", var.a]`, `[var.a]`, reasonNotShown},
		{"constants in a list in a list", `[[1], var.a]`, `[[2], var.a]`, reasonNotShown},
		{"a constant in an object in an object", `{ a = { b = 1 }, c = var.a }`, `{ a = { b = 2 }, c = var.a }`, reasonNotShown},
		{"a constant key added", `{ x = var.a }`, `{ w = 1, x = var.a }`, reasonNotShown},
		{"a constant key removed", `{ w = 1, x = var.a }`, `{ x = var.a }`, reasonNotShown},
		{"the keys in another order beside a change", `{ w = 1, x = var.a }`, `{ x = var.a, w = 2 }`, reasonNotShown},
		{"text beside an input", `"${var.a}-x"`, `"${var.a}-y"`, reasonNotShown},
		{"text moves across an input", `"/aws/${var.a}/logs"`, `"/${var.a}/aws/logs"`, reasonNotShown},
		{"text moves inside a singleton", `["/aws/${var.a}/logs"]`, `["/${var.a}/aws/logs"]`, reasonNotShown},
		{"two changed parts with a constant", `"/aws/${local.word}/logs"`, `"/${local.word}/aws/logs"`, ""},
		{"only the old template is constant", `"/aws/aws/logs"`, `"/${var.a}/aws/logs"`, reasonNotShown},
		{"unified object without schema", `{a=var.a,b="1"}`, `{a=var.a,b=1}`, reasonNotShown},
		{"bool without schema", boolBefore, boolAfter, reasonNotShown},
		{"single element without schema", `["${var.a}-x"]`, `["${var.a}-y"]`, reasonNotShown},
		{"implicit number without schema", `"${var.a}0"`, `"${var.a}00"`, reasonNotShown},
		{"binary exponent without schema", `"${var.a}p0"`, `"${var.a}p1"`, reasonNotShown},
		{"numeric interpolation", `"${var.a}${0}"`, `"${var.a}${0}0"`, reasonNotShown},
		{"numeric text in a singleton", `["${var.a}0"]`, `["${var.a}00"]`, reasonNotShown},
		{"common text around a move", `"p${var.b}/aws/${var.a}/logs${var.b}q"`, `"p${var.b}/${var.a}/aws/logs${var.b}q"`, reasonNotShown},
		{"explicit number", `tonumber("${var.a}0")`, `tonumber("${var.a}00")`, reasonNotShown},
		{"function around a template", `upper("${var.a}-x")`, `upper("${var.a}-y")`, reasonNotShown},
		{"a removed constant", `"a"`, ``, ""},
		{"an added constant", ``, `"a"`, ""},
		// No caller of the base sets a variable the change adds.
		{"an input behind a local in place of a constant", `"a"`, `local.plain`, reasonNotShown},
		{"a variable the base has, null by default", ``, `var.old`, reasonNotShown},
		{"an added variable, null by default", ``, `var.unset`, ""},
		{"an added variable that keeps the constant", `"a"`, `var.word`, ""},
		{"an added variable that keeps the constant, behind locals", `local.also`, `local.fresh`, ""},
		{"an added variable that keeps the constant, in an object", `{ x = "a", y = var.a }`, `{ x = var.word, y = var.a }`, reasonNotShown},
		{"an added variable that keeps a number", `1`, `var.one`, ""},
		{"an added variable with another default", `"STANDARD"`, `var.word`, reasonNotShown},
		{"an added variable with a default for no argument", ``, `var.word`, reasonNotShown},
		{"an added variable, null in place of a constant", `"a"`, `var.unset`, reasonNotShown},
		{"an added variable whose type converts the default", `"1"`, `var.text_one`, reasonNotShown},
		{"an added variable in place of an input", `var.a`, `var.word`, reasonNotShown},
		{"an added variable with no default", ``, `var.required`, reasonNotShown},
		{"an attribute of an added variable", ``, `var.unset.x`, reasonNotShown},
		{"an added variable in a template", `"a"`, `"${var.word}"`, reasonNotShown},
		{"an added argument with a branch", ``, `coalesce(var.a, var.b)`, reasonNotShown},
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
	t.Run("a variable the base can declare in JSON", func(t *testing.T) {
		t.Parallel()
		base := map[string]string{"variables.tf": evidenceVars, "x.tf.json": "{\"variable\":{\"unset\":{}}}", "main.tf": "resource \"a_b\" \"c\" {\n}\n"}
		head := map[string]string{"variables.tf": evidenceVars, "added.tf": addedVars, "main.tf": "resource \"a_b\" \"c\" {\n  n = var.unset\n}\n"}
		r := runPair(t, base, head, "")
		if !slices.ContainsFunc(r.Triggers, func(tr Trigger) bool {
			return deref(tr.Attribute) == "n" && slices.Contains(tr.Levels, LevelL4) && deref(tr.Reason) == reasonNotShown
		}) {
			t.Errorf("got %s", mustJSON(t, r))
		}
	})
	t.Run("a local beside a JSON file", func(t *testing.T) {
		t.Parallel()
		tree := func(e string) map[string]string {
			return map[string]string{"variables.tf": evidenceVars, "x.tf.json": "{}", "main.tf": locals + "resource \"a_b\" \"c\" {\n  n = " + e + "\n}\n"}
		}
		tr := find(t, runPair(t, tree("var.a"), tree("local.plain"), ""), "main.tf", "a_b.c", "n")
		if !strings.Contains(deref(tr.Reason), reasonNotShown) {
			t.Errorf("got %s", mustJSON(t, tr))
		}
	})
}

// A set can fold the new element into one the example already passes.
// A list must keep both. The distinction applies inside blocks too.
func TestCollectionEvidence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, kind, before, after, want string }{
		{"set addition", "set", `[var.a]`, `[var.a, "api.example.com"]`, StateUnverifiable},
		{"set removal", "set", `["x", var.a]`, `[var.a]`, StateUnverifiable},
		{"set replacement", "set", `[var.a, var.b, "x"]`, `[var.a, var.b, "y"]`, StateUnverifiable},
		{"constant set", "set", `["x"]`, `["x", "y"]`, StateCovered},
		{"singleton set", "set", `["${var.a}-x"]`, `["${var.a}-y"]`, StateCovered},
		{"singleton can still hide a change", "set", `["/aws/${var.a}/logs"]`, `["/${var.a}/aws/logs"]`, StateUnverifiable},
		{"list addition", "list", `[var.a]`, `[var.a, "api.example.com"]`, StateCovered},
		{"list replacement", "list", `[var.a, "x"]`, `[var.a, "y"]`, StateCovered},
		{"list with an unchanged middle", "list", `["x", var.a, "y"]`, `["a", var.a, "b"]`, StateCovered},
	} {
		t.Run(c.name, func(t *testing.T) {
			attr := fmt.Sprintf(`{"n":{"type":["%s","string"],"optional":true}}`, c.kind)
			inner := `{"inner":{"nesting_mode":"list","block":{"attributes":` + strings.Replace(attr, `"n"`, `"hosts"`, 1) + `}}}`
			sch := writeJSON(t, "schema.json", `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/a":{
				"resource_schemas":{"a_b":{"version":0,"block":{"attributes":`+attr+`,
				"block_types":{"rule":{"nesting_mode":"list","block":{"attributes":`+attr+`,"block_types":`+inner+`}}}}}}}}}`)
			for name, form := range map[string]string{
				"n":            "n = %s",
				"rule.n":       "rule { n = %s }",
				"dynamic.rule": "dynamic \"rule\" {\n    for_each = [1]\n    content {\n      inner { hosts = %s }\n    }\n  }",
			} {
				tree := func(expr string) map[string]string {
					return map[string]string{"main.tf": evidenceVars + "resource \"a_b\" \"c\" {\n  " + fmt.Sprintf(form, expr) + "\n}\n"}
				}
				r := runPair(t, tree(c.before), tree(c.after), sch)
				ev := evalWith(t, r, ladder(t, "", evidenceCoverage))
				tr := find(t, r, "main.tf", "a_b.c", name)
				if got := stateByID(ev, tr.ID); got.State != c.want {
					t.Errorf("%s: got %s (%s), want %s", name, got.State, got.Reason, c.want)
				}
				if c.kind == "list" {
					head := tree(c.after)
					head["versions.tf"] = "terraform {\n  required_providers {\n    a = { source = \"hashicorp/a\", version = \"1.0.0\" }\n  }\n}\n"
					r = runPair(t, tree(c.before), head, sch)
					if got := find(t, r, "main.tf", "a_b.c", name); deref(got.Reason) != reasonNotShown {
						t.Errorf("%s: trusted a list after the provider requirement changed", name)
					}
				}
			}
		})
	}
}

// A caller can change which type Terraform chooses for a sibling literal.
// With "hi", a string "1" and a number 1 unify to the same string. With
// 2 they need not. Adding a string beside [1] can even fail conversion.
func TestArgumentConversionEvidence(t *testing.T) {
	t.Parallel()
	const fields = `,"attributes":{"id":{"type":"string","optional":true}}}`
	for _, c := range []struct{ name, attr, base, head, want string }{
		{"dynamic map", `"type":["map","dynamic"]`, `{a=var.a,b="1"}`, `{a=var.a,b=1}`, StateUnverifiable},
		{"dynamic map addition", `"type":["map","dynamic"]`, `{a=var.a}`, `{a=var.a,b="x"}`, StateUnverifiable},
		{"dynamic list", `"type":["list","dynamic"]`, `[var.a,"1"]`, `[var.a,1]`, StateUnverifiable},
		{"dynamic field in list", `"type":["list",["object",{"x":"dynamic"}]]`, `[{x=var.a},{x="1"}]`, `[{x=var.a},{x=1}]`, StateUnverifiable},
		{"dynamic nested list", `"nested_type":{"nesting_mode":"list","attributes":{"id":{"type":"dynamic","optional":true}}}`, `[{id=var.a}]`, `[{id=var.a},{id="x"}]`, StateUnverifiable},
		{"dynamic fixed", `"type":["list","dynamic"]`, `["x"]`, `["y"]`, StateCovered},
		{"map addition", `"type":["map","string"]`, `{a=var.a}`, `{a=var.a,b="x"}`, StateCovered},
		{"map removal", `"type":["map","string"]`, `{a=var.a,b="x"}`, `{a=var.a}`, StateCovered},
		{"object", `"type":["object",{"a":"string","b":"number"}]`, `{a=var.a,b=1}`, `{b=2,a=var.a}`, StateCovered},
		{"discarded object field", `"type":["object",{"a":"string"}]`, `{a=var.a}`, `{a=var.a,b="x"}`, StateUnverifiable},
		{"nested string", `"type":["list",["object",{"x":"string"}]]`, `[{x="${var.a}0"}]`, `[{x="${var.a}00"}]`, StateCovered},
		{"nested bool", `"type":["map","bool"]`, `{x=` + boolBefore + `}`, `{x=` + boolAfter + `}`, StateUnverifiable},
		{"bool", `"type":"bool"`, boolBefore, boolAfter, StateUnverifiable},
		{"string beside a call", `"type":"string"`, `"${try(var.a, "x")}-a"`, `"${try(var.a, "x")}-b"`, StateCovered},
		{"comment text", `"type":"string"`, `"${var.a}#old"`, `"${var.a}#new"`, StateCovered},
		{"removed extra field", `"type":["object",{"a":"string"}]`, `{a=var.a,b="x"}`, `{a=var.a}`, StateUnverifiable},
		{"map with input added", `"type":["map","string"]`, `{a=var.a}`, `{a=var.a,b=var.b}`, StateUnverifiable},
		{"map with input removed", `"type":["map","string"]`, `{a=var.a,b=var.b}`, `{a=var.a}`, StateUnverifiable},
		{"list with input added", `"type":["list","string"]`, `[var.a]`, `[var.a,var.b]`, StateUnverifiable},
		{"list with input removed", `"type":["list","string"]`, `[var.a,var.b]`, `[var.a]`, StateUnverifiable},
		{"wrapped list", `"type":["list","string"]`, `"${[var.a]}"`, `"${[var.a, "x"]}"`, StateCovered},
		{"set with dynamic element", `"type":["set","dynamic"]`, `["${var.a}x"]`, `["${var.a}y"]`, StateUnverifiable},
		{"typed set of numbers", `"type":["set","number"]`, `["${var.a}0"]`, `["${var.a}00"]`, StateUnverifiable},
		{"map of strings", `"type":["map","string"]`, `{x="${var.a}0"}`, `{x="${var.a}00"}`, StateCovered},
		{"nested single", `"nested_type":{"nesting_mode":"single"` + fields, `{id="${var.a}0"}`, `{id="${var.a}00"}`, StateCovered},
		{"nested map", `"nested_type":{"nesting_mode":"map"` + fields, `{key={id=var.a}}`, `{key={id=var.a},other={id="a"}}`, StateCovered},
		{"list of sets", `"type":["list",["set","string"]]`, `[[var.a]]`, `[[var.a, "x"]]`, StateUnverifiable},
		{"object with a set", `"type":["object",{"a":["set","string"]}]`, `{a = [var.a]}`, `{a = [var.a, "x"]}`, StateUnverifiable},
		{"nested list", `"nested_type":{"nesting_mode":"list"` + fields, `[{id=var.a}]`, `[{id=var.a}, {id="x"}]`, StateCovered},
		{"nested set", `"nested_type":{"nesting_mode":"set"` + fields, `[{id=var.a}]`, `[{id=var.a}, {id="x"}]`, StateUnverifiable},
		{"number", `"type":"number"`, `"${var.a}0"`, `"${var.a}00"`, StateUnverifiable},
		// Deindenting the last line moves a space across the interpolation.
		// Both prefixes span the same bytes. Only an empty input hides the move.
		{"indented heredoc", `"type":"string"`, "<<-EOF\n\n    ${var.a} \n    end\n  EOF\n", "<<-EOF\n\n    ${var.a}\n   end\n  EOF\n", StateUnverifiable},
		{"binary exponent", `"type":"number"`, `"${var.a}p0"`, `"${var.a}p1"`, StateUnverifiable},
		{"uppercase binary exponent", `"type":"number"`, `"${var.a}P0"`, `"${var.a}P1"`, StateUnverifiable},
		{"binary exponent as text", `"type":"string"`, `"${var.a}p0"`, `"${var.a}p1"`, StateCovered},
		{"string with moved text", `"type":"string"`, `"/aws/${var.a}/logs"`, `"/${var.a}/aws/logs"`, StateUnverifiable},
		{"string", `"type":"string"`, `"${var.a}0"`, `"${var.a}00"`, StateCovered},
	} {
		t.Run(c.name, func(t *testing.T) {
			sch := writeJSON(t, "schema.json", `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/a":{
				"resource_schemas":{"a_b":{"version":0,"block":{"attributes":{"n":{"optional":true,`+c.attr+`}}}}}}}}`)
			tree := func(expr string) map[string]string {
				return map[string]string{"main.tf": evidenceVars + "resource \"a_b\" \"c\" {\n n = " + expr + "\n}\n"}
			}
			r := runPair(t, tree(c.base), tree(c.head), sch)
			tr := find(t, r, "main.tf", "a_b.c", "n")
			if got := stateByID(evalWith(t, r, ladder(t, "", evidenceCoverage)), tr.ID); got.State != c.want {
				t.Errorf("got %s (%s), want %s", got.State, got.Reason, c.want)
			}
		})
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
	nested := func(body string) string { return "      in {\n" + body + "      }\n" }
	labelled := func(each, k string) string {
		return "  dynamic \"rule\" {\n    for_each = " + each + "\n    labels = [var.b[rule.value]]\n    content { k = " + k + " }\n  }\n"
	}
	inner := "      dynamic \"in\" {\n        for_each = var.b\n        content {}\n      }\n"
	cases := []struct{ name, base, head, attr, reason string }{
		{"static, may be null", static(""), static(arg("var.unset")), "rule.x", reasonBlockArg},
		{"static, never null", static(""), static(arg(`"b"`)), "rule.x", ""},
		{"static, null", static(arg("1")), static(arg("null")), "rule.x", reasonBlockArg},
		{"static, removed", static(arg("1")), static(""), "rule.x", reasonBlockArg},
		{"nested, null", static(nested(arg("1"))), static(nested(arg("null"))), "rule.in.x", reasonBlockArg},
		{"nested, removed", static(nested(arg("1"))), static(nested("")), "rule.in.x", reasonBlockArg},
		{"nested, input", static(nested(arg("1"))), static(nested(arg("var.old"))), "rule.in.x", reasonNotShown},
		{"static, a branch", static(arg("[1]")), static(arg("[try(var.a, 1)]")), "rule.x", reasonNotShown},
		{"dynamic, may be null", dyn("var.a", ""), dyn("var.a", arg("var.unset")), "dynamic.rule", reasonBlockArg},
		{"dynamic, reads the element", dyn("var.a", ""), dyn("var.a", arg("rule.value.x")), "dynamic.rule", reasonNotShown},
		{"dynamic, never null", dyn("var.a", arg("1")), dyn("var.a", arg("2")), "dynamic.rule", ""},
		{"dynamic, removed", dyn("var.a", arg("1")), dyn("var.a", ""), "dynamic.rule", reasonBlockArg},
		{"dynamic, null", dyn("var.a", arg("1")), dyn("var.a", arg("null")), "dynamic.rule", reasonBlockArg},
		{"for_each in content is an argument", dyn("var.a", "      for_each = 1\n"), dyn("var.a", "      for_each = null\n"), "dynamic.rule", reasonBlockArg},
		{"dynamic, nested null", dyn("var.a", nested(arg("1"))), dyn("var.a", nested(arg("null"))), "dynamic.rule", reasonBlockArg},
		{"dynamic, nested removed", dyn("var.a", nested(arg("1"))), dyn("var.a", nested("")), "dynamic.rule", reasonBlockArg},
		{"dynamic, conditional, null", dyn("var.a ? [1] : []", arg("1")), dyn("var.a ? [1] : []", arg("null")), "dynamic.rule", reasonBlockArg},
		{"dynamic, a branch", dyn("var.a", arg("[1]")), dyn("var.a", arg("[try(rule.value.x, 1)]")), "dynamic.rule", reasonNotShown},
		{"dynamic, a branch in a static block of the content", dyn("var.a", "      in {\n        x = [1]\n      }\n"),
			dyn("var.a", "      in {\n        x = [try(rule.value.x, 1)]\n      }\n"), "dynamic.rule", reasonNotShown},
		{"dynamic, another label on a static block of the content", dyn("var.a", "      in \"l\" {\n      }\n"), dyn("var.a", "      in \"m\" {\n      }\n"), "dynamic.rule", reasonBlock},
		{"added, an empty object on the other side", "", dyn("var.off ? { x = var.b } : {}", arg("1")), "dynamic.rule", ""},
		{"added, no siblings made by default", "", dyn("var.none", nested(arg("var.a"))+nested(arg("1"))), "dynamic.rule", ""},
		{"added, an object on both sides", "", dyn("var.a != null ? { x = var.a } : { y = 1 }", arg("1")), "dynamic.rule", reasonNotShown},
		// The example sets var.a to true; a caller with false loses its rules.
		{"for_each made a conditional", dyn("var.b", arg("1")), dyn("var.a ? var.b : []", arg("2")), "dynamic.rule", reasonNotShown},
		{"for_each made a conditional behind a chain", dyn("var.b", arg("1")), dyn("var.a && var.b ? [1] : []", arg("2")), "dynamic.rule", reasonNotShown},
		{"for_each made a conditional off by default", dyn("[1]", arg("1")), dyn("var.off ? [1] : []", arg("1")+"      y = 2\n"), "dynamic.rule", reasonNotShown},
		{"another condition on the for_each", dyn("var.a ? [1] : []", arg("1")), dyn("var.b ? [1] : []", arg("2")), "dynamic.rule", reasonNotShown},
		{"an unchanged conditional for_each, and content", dyn("var.a ? [1] : []", arg("1")), dyn("var.a ? [1] : []", arg("2")), "dynamic.rule", ""},
		{"a conditional block in place of an argument", "  rule = var.b\n", dyn("var.a ? var.b : []", arg("1")), "dynamic.rule", reasonBlock},
		{"a static block in place of an argument", "  rule = var.b\n", static(""), "rule", reasonBlock},
		{"dynamic, a static block added to the content", dyn("var.a", ""), dyn("var.a", "      in {\n      }\n"), "dynamic.rule", reasonBlock},
		{"dynamic, a static block of the content in place of another", dyn("var.a", "      in {\n      }\n"), dyn("var.a", "      out {\n      }\n"), "dynamic.rule", reasonBlock},
		{"for_each and content", dyn("var.a", arg("1")), dyn("var.b", arg("2")), "dynamic.rule", reasonNotShown},
		{"for_each and content, constants", dyn("[1]", arg("1")), dyn("[1, 2]", arg("2")), "dynamic.rule", ""},
		{"for_each changes the label", labelled("[1]", "1"), labelled("[2]", "2"), "dynamic.rule", reasonNotShown},
		{"labels become null", strings.Replace(labelled("[1]", "1"), "[var.b[rule.value]]", `["x"]`, 1),
			strings.Replace(labelled("[1]", "1"), "[var.b[rule.value]]", "null", 1), "dynamic.rule", reasonBlockArg},
		{"for_each missing at base", "  dynamic \"rule\" {\n    content {}\n  }\n", dyn("[1]", ""), "dynamic.rule", reasonNotShown},
		{"for_each missing at head", dyn("[1]", ""), "  dynamic \"rule\" {\n    content {}\n  }\n", "dynamic.rule", reasonNotShown},
		{"missing iterator label", "  dynamic \"a\" \"b\" { for_each = [1] }\n", "  dynamic { for_each = [1] }\n", "dynamic", reasonNotShown},
		{"for_each beside an unchanged branch, and content", dyn("[try(var.a, 1), 1]", arg("1")), dyn("[try(var.a, 1), 2]", arg("2")), "dynamic.rule", ""},
		{"for_each through a function", dyn("var.a", arg("1")), dyn("toset(var.a)", arg("2")), "dynamic.rule", reasonNotShown},
		{"added, off by default", "", dyn("var.off ? [var.b] : []", arg("rule.value.x")), "dynamic.rule", ""},
		{"added, a chain off by default", "", dyn("var.off && var.on ? [var.b] : []", arg("rule.value.x")), "dynamic.rule", ""},
		{"added, an empty list by default", "", dyn("var.none", arg("rule.value.x")+"      in {\n        y = var.b\n      }\n"), "dynamic.rule", ""},
		{"added, off by default, a part of the content dropped", "", dyn("var.off ? [1] : []", arg("length([var.b])")), "dynamic.rule", reasonNotShown},
		{"added, off by default, a function in the made side", "", dyn("var.off ? toset(var.b) : []", arg("1")), "dynamic.rule", reasonNotShown},
		{"added, on by default", "", dyn("var.on ? [var.b] : []", arg("rule.value.x")), "dynamic.rule", reasonNotShown},
		{"added, a chain on by default", "", dyn("var.on && var.on ? [1] : []", arg("var.b")), "dynamic.rule", reasonNotShown},
		{"added, made when off", "", dyn("var.off ? [] : [1]", arg("var.b")), "dynamic.rule", reasonNotShown},
		{"added, an element by default", "", dyn("var.some", arg("rule.value")), "dynamic.rule", reasonNotShown},
		{"added, an object with attributes by default", "", dyn("var.shaped", arg("rule.value")), "dynamic.rule", reasonNotShown},
		{"added, null by default", "", dyn("var.unset", arg("1")), "dynamic.rule", reasonNotShown},
		// A caller can leave an input null, which fails the plan.
		{"added, an input in the chain", "", dyn("var.off && var.a ? [1] : []", arg("1")), "dynamic.rule", reasonNotShown},
		{"added, an input decides the for_each", "", dyn("var.a ? [1] : []", arg("1")), "dynamic.rule", reasonNotShown},
		{"added, an input is the for_each", "", dyn("var.a", arg("1")), "dynamic.rule", reasonNotShown},
		{"added, constants", "", dyn("[1]", arg("1")), "dynamic.rule", ""},
		{"added, a constant for_each and an input", "", dyn("[1]", arg("var.b")), "dynamic.rule", reasonNotShown},
		{"added static, constants", "", static(arg("1")), "rule", ""},
		{"added static, an input", "", static(arg("var.b")), "rule", reasonNotShown},
		{"added static, an added variable null by default", "", static(arg("var.unset")), "rule", ""},
		{"a removed argument beside a block of its name", "  rule = []\n" + dyn("var.a", ""), dyn("var.a", ""), "rule", reasonBlock},
		{"added, a comparison decides the for_each", "", dyn("var.a != null ? [var.a] : []", arg("rule.value.x")), "dynamic.rule", reasonNotShown},
		{"added, a branch in the content", "", dyn("var.a", arg("try(rule.value.x, null)")), "dynamic.rule", reasonNotShown},
		{"added, a branch in the made side", "", dyn("var.a != null ? try([var.a.x], [1]) : []", arg("1")), "dynamic.rule", reasonNotShown},
		{"added, both sides make one", "", dyn("var.a != null ? [var.a] : [1]", arg("1")), "dynamic.rule", reasonNotShown},
		{"a core lookup in the content, beside an unchanged inner block", dyn("var.a", arg("[1]")+inner), dyn("var.a", arg("[core::lookup(rule.value, \"x\", 1)]")+inner), "dynamic.rule", reasonBlock},
		{"a literal beside an unchanged inner block", dyn("var.a", arg("1")+inner), dyn("var.a", arg("2")+inner), "dynamic.rule", reasonBlock},
		{"for_each and content, the old one had a branch", dyn("try(var.a, [])", arg("1")), dyn("var.a != null ? [var.a] : []", arg("2")), "dynamic.rule", reasonNotShown},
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

// TestIteratorEvidence: an example with a single "a" element can plan the
// same while another caller passes "b". The iterator can hide a module local
// or variable, or select another value in otherwise unchanged content.
func TestIteratorEvidence(t *testing.T) {
	t.Parallel()
	block := func(label, iterator, each, body string) string {
		if iterator != "" {
			iterator = "    iterator = " + iterator + "\n"
		}
		return "locals { value = \"a\" }\nlocals { items = [1] }\nresource \"a_b\" \"c\" {\n  dynamic \"" + label + "\" {\n" +
			iterator + "    for_each = " + each + "\n    content {\n" + body + "    }\n  }\n}\n"
	}
	const (
		literal = "      x = [\"a\"]\n"
		local   = "      x = [local.value]\n"
		lookup  = "      in {\n        x = var.b[rule.value]\n      }\n"
	)
	for _, c := range []struct{ name, label, iterator, before, after, base, head, reason string }{
		{"local at base", "rule", "local", "var.a", "var.a", local, literal, reasonNotShown},
		{"local at head", "rule", "local", "var.a", "var.a", literal, local, reasonNotShown},
		{"added read", "rule", "local", "var.a", "var.a", "", local, reasonNotShown},
		{"implicit local", "local", "", "var.a", "var.a", literal, local, reasonNotShown},
		{"variable default", "rule", "var", "var.a", "var.a", "      x = { v = \"a\" }\n", "      x = { v = var.value }\n", reasonNotShown},
		{"changed element", "rule", "", `["a"]`, `["b"]`, lookup + "      k = 1\n", lookup + "      k = 1.0\n", reasonNotShown},
		{"same element", "rule", "", "var.a", "var.a", lookup + "      k = 1\n", lookup + "      k = 2\n", ""},
		{"same shadowed read", "rule", "local", "var.a", "var.a", local + "      k = 1\n", local + "      k = 2\n", ""},
		{"literal beside iterator", "rule", "", "var.a", "var.a", "      x = { v = rule.value, k = 1 }\n", "      x = { v = rule.value, k = 2 }\n", reasonNotShown},
		{"iterator outside its scope", "rule", "var", "[var.a, 1]", "[var.a, 2]", literal, "      x = [\"b\"]\n", ""},
		{"module local", "rule", "item", "var.a", "var.a", literal, local, ""},
		{"fixed for_each behind a local", "rule", "", "[2]", "local.items", literal, "      x = [\"b\"]\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := block(c.label, c.iterator, c.before, c.base)
			after := block(c.label, c.iterator, c.after, c.head)
			if c.iterator == "var" {
				after += "variable \"value\" { default = \"a\" }\n"
			}
			tr, ok, why := evidence(t, before, after, "dynamic."+c.label)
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
		{"a branch in an argument", "  n = try(var.a, var.b)\n", reasonWhole + "the argument n can hide a part of its value"},
		{"a branch in an argument of a block", "  outer {\n    x = var.a ? 1 : 2\n  }\n", reasonWhole + "the argument x can hide a part of its value"},
		{"a core function that picks", "  n = core::coalesce(var.a, var.b)\n", reasonWhole + "the argument n can hide a part of its value"},
		{"an index", "  n = var.a[0]\n", reasonWhole + "the argument n can hide a part of its value"},
		{"a provisioner", "  provisioner \"local-exec\" {\n    command = tostring(parseint(var.a, 10))\n  }\n", reasonWhole + "a provisioner block runs at apply"},
		{"a provisioner at destroy", "  provisioner \"local-exec\" {\n    when    = destroy\n    command = \"a\"\n  }\n", reasonWhole + "a provisioner block runs at apply"},
		{"a connection", "  connection {\n    host = var.a\n  }\n", reasonWhole + "a connection block runs at apply"},
		{"a block of the provider named connection", "  outer {\n    connection {\n      host = var.a\n    }\n  }\n", ""},
		{"a lifecycle with arguments", "  lifecycle {\n    create_before_destroy = true\n    ignore_changes        = [n]\n  }\n", ""},
		{"a precondition", "  lifecycle {\n    precondition {\n      condition     = var.a\n      error_message = \"a\"\n    }\n  }\n", reasonWhole + "lifecycle block precondition can run at apply"},
		{"a postcondition", "  lifecycle {\n    postcondition {\n      condition     = self.n == 1\n      error_message = \"a\"\n    }\n  }\n", reasonWhole + "lifecycle block postcondition can run at apply"},
		{"timeouts", "  timeouts {\n    create = var.a\n  }\n", ""},
		{"timeouts with a branch", "  timeouts {\n    create = try(var.a.create, null)\n  }\n", reasonWhole + "the argument create can hide a part of its value"},
		{"a dynamic timeouts block", "  dynamic \"timeouts\" {\n    for_each = var.a\n    content {}\n  }\n", reasonWhole + "it holds a dynamic block timeouts"},
		{"a block with labels", "  outer \"l\" {\n    x = var.a\n  }\n", ""},
		{"count made it, a local in both conditions", "  count = local.make && local.both ? 1 : 0\n", ""},
		{"count with no branch", "  count = 1\n", ""},
		{"count made it", "  count = var.a && var.b ? 1 : 0\n", ""},
		{"count, a comparison in the chain", "  count = var.a && var.b != null ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count made it, behind a local", "  count = local.make ? 1 : 0\n", ""},
		{"count made it, the other side", "  count = var.a ? 0 : 1\n", ""},
		{"count, the other side of a chain", "  count = var.a && var.b ? 0 : 1\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, an attribute of a local", "  count = local.table.x ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count drops the value", "  count = length([var.a])\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a function in the condition", "  count = length(var.a) > 0 ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a function in a chain", "  count = var.a && tobool(var.b) ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a function in the made side", "  count = var.a ? length([var.b]) : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a negated condition", "  count = !var.a ? 0 : 1\n", reasonWhole + "the argument count can hide a part of its value"},
		{"for_each through a function", "  for_each = toset(var.a)\n", reasonWhole + "the argument for_each can hide a part of its value"},
		{"for_each of a variable", "  for_each = var.a\n", ""},
		{"a name through a function", "  n = replace(var.a, \"_\", \"-\")\n", reasonWhole + "the argument n can hide a part of its value"},
		{"count, either condition", "  count = local.either ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a local in a cycle", "  count = local.loop ? 1 : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, both sides make one", "  count = var.a ? 1 : 2\n", reasonWhole + "the argument count can hide a part of its value"},
		{"count, a branch in the made side", "  count = var.a ? length(try(var.b, [])) : 0\n", reasonWhole + "the argument count can hide a part of its value"},
		{"for_each over a for expression", "  for_each = { for k, v in var.a : k => v if v.on }\n", reasonWhole + "the argument for_each can hide a part of its value"},
		{"count inside a block is no gate", "  outer {\n    count = var.a ? 1 : 0\n  }\n", reasonWhole + "the argument count can hide a part of its value"},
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
	for arg, reason := range map[string]string{"var.a": "", "try(var.a, 1)": reasonWhole + "the argument n can hide a part of its value"} {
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

// TestExistingInstanceEvidence: the instances of a resource, data source or
// module call the base has are never judged by a condition the example meets.
func TestExistingInstanceEvidence(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, base, head string) map[string]string {
		t.Helper()
		tree := func(s string) map[string]string { return map[string]string{"variables.tf": evidenceVars, "main.tf": s} }
		r := runPair(t, tree(base), tree(head), "")
		b, err := ReadBehaviour(writeJSON(t, "behaviour.json", string(mustJSON(t, r))))
		if err != nil {
			t.Fatal(err)
		}
		tr, _ := states(evalWith(t, b, ladder(t, "", evidenceCoverage)))
		out := map[string]string{}
		for _, x := range r.Triggers {
			out[x.Category+" "+x.ChangeKind+" "+deref(x.Address)+" "+deref(x.Attribute)] = tr[x.ID]
		}
		return out
	}
	for name, open := range map[string]string{"resource": `resource "a_b" "c" {`, "data": `data "a_b" "c" {`, "module": "module \"x\" {\n  source = \"./x\""} {
		for attr, sides := range map[string][2]string{
			"count":    {"", "  count = var.a ? 1 : 0\n"},
			"for_each": {"  for_each = var.b\n", "  for_each = var.a ? var.b : {}\n"},
		} {
			t.Run(name+" "+attr, func(t *testing.T) {
				t.Parallel()
				seen := false
				for k, state := range run(t, open+"\n"+sides[0]+"  n = 1\n}\n", open+"\n"+sides[1]+"  n = 1\n}\n") {
					seen = true
					if state != StateUnverifiable {
						t.Errorf("%s: %s", k, state)
					}
				}
				if !seen {
					t.Error("no trigger")
				}
			})
		}
	}
	// A moved address reads as an added resource; its old address stays open.
	for name, tc := range map[string]struct{ base, head, from string }{
		"moved":             {"resource \"a_b\" \"old\" {\n  n = 1\n}\n", "", "a_b.old"},
		"moved an instance": {"resource \"a_b\" \"old\" {\n  for_each = var.b\n  n = 1\n}\n", "resource \"a_b\" \"old\" {\n  for_each = var.b\n  n = 1\n}\n", "a_b.old[\"k\"]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := run(t, tc.base, tc.head+"resource \"a_b\" \"c\" {\n  count = var.a ? 1 : 0\n  n = 1\n}\nmoved {\n  from = "+tc.from+"\n  to = a_b.c[0]\n}\n")
			open := false
			for _, state := range got {
				open = open || state == StateUnverifiable
			}
			if !open {
				t.Errorf("no trigger is open: %v", got)
			}
		})
	}
}
