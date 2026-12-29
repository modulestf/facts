package behaviour

import (
	"slices"
	"strings"
	"testing"
)

const passSchema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/aws":{
"resource_schemas":{"aws_thing":{"version":0,"block":{
  "attributes":{
    "n":{"type":"number","optional":true},
    "s":{"type":"string","optional":true},
    "set":{"type":["set","string"],"optional":true},
    "m":{"type":["map","string"],"optional":true},
    "dyn":{"type":"dynamic","optional":true},
    "wo":{"type":"string","optional":true,"write_only":true},
    "obj":{"nested_type":{"nesting_mode":"single","attributes":{"inner":{"type":"string","optional":true}}},"optional":true}},
  "block_types":{"rule":{"nesting_mode":"list","block":{"attributes":{"x":{"type":"string","optional":true}}}}}}}},
"data_source_schemas":{"aws_thing":{"version":0,"block":{"attributes":{"s":{"type":"string","optional":true}}}},"aws_look":{"version":0,"block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}`

// variableX is a variable x of a type with more arguments.
func variableX(typ, more string) string {
	return "variable \"x\" {\n  type = " + typ + "\n" + more + "}\n"
}

const thing = "resource \"aws_thing\" \"t\" {\n}\n"

func thingWith(body string) string {
	return "resource \"aws_thing\" \"t\" {\n  " + body + "\n}\n"
}

// TestPassThroughLevels: an added argument that is exactly an existing
// variable with a null default selects L1 in place of L4, with the null case
// in its sweep. Every nearest other shape keeps L4.
func TestPassThroughLevels(t *testing.T) {
	t.Parallel()
	sch := writeJSON(t, "schema.json", passSchema)
	const null = "  default = null\n"
	num := variableX("number", null)
	text := variableX("string", null)
	for name, tc := range map[string]struct {
		base, head string
		want       string
	}{
		"a number":                {num + thing, num + thingWith("n = var.x"), LevelL1},
		"a number to a string":    {num + thing, num + thingWith("s = var.x"), LevelL1},
		"a set to a set":          {variableX("set(string)", null) + thing, variableX("set(string)", null) + thingWith("set = var.x"), LevelL1},
		"a described variable":    {num + thing, variableX("number", null+"  description = \"d\"\n") + thingWith("n = var.x"), LevelL1},
		"another variable's name": {num + "variable \"y\" {}\n" + thing, num + "variable \"y\" {}\n" + thingWith("n = var.y"), LevelL4},

		"a default":                  {variableX("number", "  default = 3\n") + thing, variableX("number", "  default = 3\n") + thingWith("n = var.x"), LevelL4},
		"no default":                 {variableX("number", "") + thing, variableX("number", "") + thingWith("n = var.x"), LevelL4},
		"a default at the head":      {num + thing, variableX("number", "  default = 3\n") + thingWith("n = var.x"), LevelL4},
		"a default at the base":      {variableX("number", "  default = 3\n") + thing, num + thingWith("n = var.x"), LevelL4},
		"an added variable":          {thing, num + thingWith("n = var.x"), LevelL4},
		"an ephemeral variable":      {variableX("string", null+"  ephemeral = true\n") + thing, variableX("string", null+"  ephemeral = true\n") + thingWith("s = var.x"), LevelL4},
		"ephemeral at the head":      {text + thing, variableX("string", null+"  ephemeral = true\n") + thingWith("s = var.x"), LevelL4},
		"a sensitive variable":       {variableX("string", null+"  sensitive = true\n") + thing, variableX("string", null+"  sensitive = true\n") + thingWith("s = var.x"), LevelL4},
		"not nullable":               {variableX("string", null+"  nullable = false\n") + thing, variableX("string", null+"  nullable = false\n") + thingWith("s = var.x"), LevelL4},
		"a string to a number":       {text + thing, text + thingWith("n = var.x"), LevelL4},
		"a list to a string":         {variableX("list(string)", null) + thing, variableX("list(string)", null) + thingWith("s = var.x"), LevelL4},
		"a list to a set":            {variableX("list(string)", null) + thing, variableX("list(string)", null) + thingWith("set = var.x"), LevelL4},
		"any":                        {variableX("any", null) + thing, variableX("any", null) + thingWith("s = var.x"), LevelL4},
		"a set of any":               {variableX("set(any)", null) + thing, variableX("set(any)", null) + thingWith("set = var.x"), LevelL4},
		"an attribute of a variable": {variableX("map(string)", null) + thing, variableX("map(string)", null) + thingWith("m = var.x.k"), LevelL4},
		"no type":                    {"variable \"x\" {\n" + null + "}\n" + thing, "variable \"x\" {\n" + null + "}\n" + thingWith("s = var.x"), LevelL4},
		"a dynamic attribute":        {text + thing, text + thingWith("dyn = var.x"), LevelL4},
		"a nested attribute type":    {text + thing, text + thingWith("obj = var.x"), LevelL4},
		"a write-only attribute":     {text + thing, text + thingWith("wo = var.x"), LevelL4},
		"an unknown attribute":       {text + thing, text + thingWith("nope = var.x"), LevelL4},
		"a function":                 {text + thing, text + thingWith("s = upper(var.x)"), LevelL4},
		"parentheses":                {text + thing, text + thingWith("s = (var.x)"), LevelL4},
		"a template":                 {text + thing, text + thingWith("s = \"${var.x}\""), LevelL4},
		"an index":                   {text + thing, text + thingWith("s = var[\"x\"]"), LevelL4},
		"a local":                    {text + "locals {\n  l = var.x\n}\n" + thing, text + "locals {\n  l = var.x\n}\n" + thingWith("s = local.l"), LevelL4},
		"a literal":                  {thing, thingWith("s = \"a\""), LevelL4},
		"a modified argument":        {text + thingWith("s = \"a\""), text + thingWith("s = var.x"), LevelL4},
		"a removed argument":         {text + thingWith("s = var.x"), text + thing, LevelL4},
		"a nested block":             {text + thingWith("rule {\n  }"), text + thingWith("rule {\n    x = var.x\n  }"), LevelL4},
		"a changed provider floor":   {text + thing, "terraform {\n  required_providers {\n    aws = {\n      source = \"hashicorp/aws\"\n    }\n  }\n}\n" + text + thingWith("s = var.x"), LevelL4},
	} {
		r := runPair(t, map[string]string{"main.tf": tc.base}, map[string]string{"main.tf": tc.head}, sch)
		var got []Trigger
		for _, tr := range r.Triggers {
			if str(tr.Address) == "aws_thing.t" && tr.Category != CatUnknownPropagation {
				got = append(got, tr)
			}
		}
		if len(got) != 1 || !slices.Equal(got[0].Levels, []string{tc.want}) {
			t.Errorf("%s: want one trigger at %s, got %+v", name, tc.want, got)
			continue
		}
		if tc.want == LevelL1 && (!slices.Contains(caseLabels(got[0]), "null") || len(got[0].Cases) < 2) {
			t.Errorf("%s: cases %v", name, caseLabels(got[0]))
		}
	}
	// A data source argument, no schema, and a file that may override the
	// variable keep L4.
	data := "data \"aws_look\" \"t\" {\n"
	l4 := func(name string, base, head map[string]string, schemaFile string) {
		t.Helper()
		for _, tr := range runPair(t, base, head, schemaFile).Triggers {
			if tr.Category == CatUnclassified && !slices.Equal(tr.Levels, []string{LevelL4}) {
				t.Errorf("%s: %s levels %v", name, str(tr.Address), tr.Levels)
			}
		}
	}
	l4("a data source", map[string]string{"main.tf": text + data + "}\n"}, map[string]string{"main.tf": text + data + "  name = var.x\n}\n"}, sch)
	twin := "data \"aws_thing\" \"t\" {\n"
	l4("a data source with a resource's name", map[string]string{"main.tf": text + twin + "}\n"}, map[string]string{"main.tf": text + twin + "  s = var.x\n}\n"}, sch)
	l4("no schema", map[string]string{"main.tf": text + thing}, map[string]string{"main.tf": text + thingWith("s = var.x")}, "")
	for _, f := range []string{"override.tf.json", "a.tofu"} {
		l4(f, map[string]string{"main.tf": text + thing, f: "{}"}, map[string]string{"main.tf": text + thingWith("s = var.x"), f: "{}"}, sch)
	}
}

// TestPassThroughEval: the sweep of a passed variable lists what it changes
// for a caller who sets it. Neither claims nor a sweep that shows nothing
// ever verify it, and a plan does not cover it.
func TestPassThroughEval(t *testing.T) {
	t.Parallel()
	sch := writeJSON(t, "schema.json", passSchema)
	v := variableX("string", "  default = null\n")
	b := runPair(t, map[string]string{"main.tf": v + thing}, map[string]string{"main.tf": v + thingWith("s = var.x")}, sch)
	id := onlyTrigger(t, b).ID
	const in = `"inputs":{"x":{"value":"a","unknown":false,"null":false,"omitted":false}}}`
	nullCase := `{"case":"null","known":true,"unknown_mask":false,"value":null,"inputs":{"x":{"value":null,"unknown":false,"null":true,"omitted":false}}}`
	typBase := `{"case":"typical","known":true,"unknown_mask":false,"value":null,` + in
	typHead := `{"case":"typical","known":true,"unknown_mask":false,"value":"a",` + in
	withCases(t, b, id, nullCase, typBase)
	planned := `{"class":"complete","examples":[{"dir":".","head":"planned","base":null,"addresses":["aws_thing.t"],"attributes":{"aws_thing.t":["s"]}}]}`
	claims := []string{
		claim("C-1", PredExprEquals, `{"node":"`+id+`","revision":"base","inputs":{"x":"a"},"expected":null}`),
		claim("C-2", PredExprEquals, `{"node":"`+id+`","revision":"head","inputs":{"x":"a"},"expected":"a"}`),
	}
	want := []string{id + "|L1|typical|value"}
	for name, cl := range map[string][]string{"no claims": nil, "claims that state both sides": claims} {
		s := evalWith(t, b, ladder(t, sweepRun(id, "L1", nullCase+","+typBase, nullCase+","+typHead), planned), cl...).Triggers[0]
		if s.State != StateUnverifiable || s.Complete == nil || !*s.Complete || !slices.Equal(s.Outstanding, want) || s.EvidenceDigest == "" {
			t.Errorf("%s: %+v", name, s)
		}
	}
	same := nullCase + "," + typBase
	s := evalWith(t, b, ladder(t, sweepRun(id, "L1", same, same), planned)).Triggers[0]
	if s.State != StateUnverifiable || s.Complete == nil || *s.Complete || !strings.Contains(s.Reason, reasonPassThrough) {
		t.Errorf("no difference: %+v", s)
	}
	if s := evalWith(t, b, ladder(t, "", planned)).Triggers[0]; s.State != StateUnverifiable || *s.Complete {
		t.Errorf("no run: %+v", s)
	}
}
