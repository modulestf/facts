package behaviour

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

const optionalMap = `map(object({
  name = string # required
  flags = object({
    on = optional(bool) // nested
    rank = number
  })
  note = /* optional */ optional(string)
}))`

func inputTrigger(t *testing.T, typ, attrs string) Trigger {
	t.Helper()
	mod := func(expr string) map[string]string {
		return map[string]string{"main.tf": "variable \"items\" {\n type = " + typ + "\n" + attrs + "\n}\noutput \"out\" { value = " + expr + " }\n"}
	}
	return onlyTrigger(t, runPair(t, mod("var.items"), mod("values(var.items)"), ""))
}

func TestOptionalCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, attrs string
		nullable    bool
	}{
		{"unset", "", true},
		{"true", " nullable = true", true},
		{"false", " nullable = false", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := inputTrigger(t, optionalMap, tc.attrs)
			typ := tr.ReferencedInputs[0].Type
			got := parseType(typ)
			if strings.ContainsAny(typ, "#/") || got == cty.NilType || !got.Equals(parseType(optionalMap)) {
				t.Fatalf("fixture type lost the declaration: %q", typ)
			}
			var values []string
			var unknown, null bool
			for _, c := range tr.Cases {
				in := c.Inputs["items"]
				switch {
				case in.Unknown:
					unknown = true
				case in.Null:
					null = true
				case len(in.UnknownElements) == 0:
					values = append(values, string(in.Value))
				}
			}
			slices.Sort(values)
			want := []string{`{"k":{"flags":{"on":true,"rank":1},"name":"a","note":"a"}}`, `{"k":{"flags":{"rank":1},"name":"a"}}`, `{}`, `{"k":null}`}
			slices.Sort(want)
			if !slices.Equal(values, want) || !unknown || null != tc.nullable {
				t.Errorf("cases: %s, reason: %s", mustJSON(t, tr.Cases), deref(tr.Reason))
			}
		})
	}
}

func TestUnsupportedCaseType(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{`map(object({x=optional(bool,true)}))`, `object({x=optional(list(bogus))})`, `optional(string)`, `map(unknown)`,
		strings.Repeat("list(", 20) + "object({x=optional(bool)})" + strings.Repeat(")", 20),
		`object({"bad key"=optional(bool)})`, `object({x=optional(string...)})`,
		"object({x=optional(tuple([" + strings.Repeat("string,", 200) + "]))})",
	} {
		t.Run(typ, func(t *testing.T) {
			tr := inputTrigger(t, typ, "")
			if len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "type") {
				t.Errorf("unsupported input: %s", mustJSON(t, tr))
			}
		})
	}
}

func TestOptionalSweepAlwaysIncomplete(t *testing.T) {
	t.Parallel()
	// The complete sample sees 1 -> 2, but misses 7 -> 8 when a alone is set.
	mod := func(mixed, both string) map[string]string {
		return map[string]string{"main.tf": `variable "items" {
  type = object({ a = optional(bool), b = optional(bool) })
}
output "out" {
  value = var.items == null ? 1 : (var.items.a == true ? (var.items.b == null ? ` + mixed + ` : ` + both + `) : 1)
}
`}
	}
	tr := onlyTrigger(t, runPair(t, mod("7", "1"), mod("8", "2"), ""))
	l := sameLadder(tr)
	if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete || !strings.Contains(ts.Reason, reasonDiffers) {
		t.Fatalf("silent sweep: %+v", ts)
	}
	obs := l.Runs[0].Observations
	obs.Head = slices.Clone(obs.Head)
	obs.Head[0].Value = raw(2)
	if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete || len(ts.Outstanding) != 1 || len(ts.Changes) != 1 || ts.Changes[0].Explained {
		t.Errorf("unexplained difference: %+v", ts)
	}
	known := map[string]json.RawMessage{"items": tr.Cases[0].Inputs["items"].Value}
	claims := []Claim{
		{ClaimID: "C-1", PredicateType: PredExprEquals, Node: tr.ID, Revision: "base", Inputs: known, Expected: raw(1)},
		{ClaimID: "C-2", PredicateType: PredExprEquals, Node: tr.ID, Revision: "head", Inputs: known, Expected: raw(2)},
	}
	if ts := Evaluate(&Report{Triggers: []Trigger{tr}}, l, claims, nil).Triggers[0]; ts.State != StateUnverifiable ||
		ts.Complete == nil || *ts.Complete || len(ts.Outstanding) != 0 || len(ts.Changes) != 1 || !ts.Changes[0].Explained {
		t.Errorf("explained difference: %+v", ts)
	}
	obs.Head = obs.Head[1:]
	if ts := evalTrigger(tr, l, nil, nil, nil, false); !strings.Contains(ts.Reason, "missing") {
		t.Errorf("incomplete sweep: %+v", ts)
	}
}

func TestOptionalCasesNestedCollections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ typ, full, required string }{
		{`object({x=optional(number)})`, `{"x":1}`, `{}`},
		{`list(object({id=string, flag=optional(bool)}))`, `[{"flag":true,"id":"a"}]`, `[{"id":"a"}]`},
		{`set(object({id=string, flag=optional(bool)}))`, `[{"flag":true,"id":"a"}]`, `[{"id":"a"}]`},
		{`tuple([object({x=optional(number)}),bool,tuple([])])`, `[{"x":1},true,[]]`, `[{},true,[]]`},
		{`map(list(object({a=optional(string)})))`, `{"k":[{"a":"a"}]}`, `{"k":[{}]}`},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			tr := inputTrigger(t, tc.typ, "")
			byID := map[string]string{}
			for _, c := range tr.Cases {
				byID[c.ID] = string(c.Inputs["items"].Value)
			}
			if byID["typical"] != tc.full || byID["required-only"] != tc.required {
				t.Errorf("cases: %v", byID)
			}
			if two, ok := byID["two"]; ok && two != `[{"flag":true,"id":"a"},{"id":"a"}]` {
				t.Errorf("order case: %s", two)
			}
		})
	}
}

func TestCaseTypeRefusals(t *testing.T) {
	t.Parallel()
	typ := "list(bogus)"
	if states, why := refStates(RefDetail{Text: "aws_test.example.names", Kind: "resource", Type: &typ}, literalSet{}); len(states) != 0 || why == "" {
		t.Errorf("unsupported reference type: %v, %q", states, why)
	}
	if parseType("map(") != cty.NilType || parseType("any") != cty.DynamicPseudoType {
		t.Error("invalid syntax and any must be distinct")
	}
	mod := func(v string) map[string]string {
		return map[string]string{"main.tf": "variable \"items\" {\n type = map(object({x=optional(bool," + v + ")}))\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod("true"), mod("false"), ""))
	if tr.Category != CatTypeValidation || len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "type") {
		t.Errorf("type change: %s", mustJSON(t, tr))
	}
}

func TestOptionalDeclarationRefused(t *testing.T) {
	t.Parallel()
	for _, attrs := range []string{" nullable = var.other", " nullable = false\n default = null", ` default = "string"`} {
		t.Run(attrs, func(t *testing.T) {
			tr := inputTrigger(t, optionalMap, attrs)
			if len(tr.Cases) != 0 || tr.Reason == nil {
				t.Errorf("unsupported declaration: %s", mustJSON(t, tr))
			}
		})
	}
}

// The variable of a type change need not be a reference in either text.
// A report read back for evaluation must still keep the sweep incomplete.
func TestOptionalTypeChangeSweep(t *testing.T) {
	t.Parallel()
	mod := func(typ string) map[string]string {
		return map[string]string{"main.tf": "variable \"items\" {\n type = " + typ + "\n}\n"}
	}
	before := strings.Replace(optionalMap, "note = /* optional */ optional(string)", "", 1)
	report := runPair(t, mod(before), mod(optionalMap), "")
	var read Report
	if err := json.Unmarshal(mustJSON(t, report), &read); err != nil {
		t.Fatal(err)
	}
	tr := onlyTrigger(t, &read)
	if len(tr.ReferencedInputs) != 0 || len(tr.Cases) == 0 {
		t.Fatalf("type change: %s", mustJSON(t, tr))
	}
	if ts := evalOne(tr, sameLadder(tr)); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete || !strings.Contains(ts.Reason, reasonDiffers) {
		t.Errorf("silent type change: %+v", ts)
	}
}

func TestOptionalSweepOverCap(t *testing.T) {
	t.Parallel()
	mod := func(expr string) map[string]string {
		return map[string]string{"main.tf": "variable \"a\" { type = " + optionalMap + " }\nvariable \"b\" { type = " + optionalMap + " }\nresource \"terraform_data\" \"test\" {\n for_each = " + expr + "\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod("var.a"), mod("merge(var.a, var.b)"), ""))
	if len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "more than 32") {
		t.Errorf("strict sweep: %s", mustJSON(t, tr))
	}
}

func TestRequiredObjectCases(t *testing.T) {
	t.Parallel()
	for _, comment := range []string{"", " # optional", " /* plain */"} {
		typ := "map(object({\n name = string" + comment + "\n enabled = bool\n}))"
		tr := inputTrigger(t, typ, " nullable = false")
		if len(tr.Cases) == 0 || string(tr.Cases[0].Inputs["items"].Value) != `{"k":{"enabled":true,"name":"a"}}` {
			t.Fatalf("object with comment %q: %s", comment, mustJSON(t, tr))
		}
		for _, c := range tr.Cases {
			if c.Inputs["items"].Null {
				t.Fatal("null for a non-nullable object map")
			}
		}
		if ts := evalOne(tr, sameLadder(tr)); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete {
			t.Errorf("required attributes only: %+v", ts)
		}
	}
}

func TestObjectValidation(t *testing.T) {
	t.Parallel()
	mod := func(n string) map[string]string {
		return map[string]string{"main.tf": "variable \"items\" {\n type = " + optionalMap + "\n validation {\n condition = length(var.items) > " + n + "\n error_message = \"Too few items.\"\n }\n}\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod("1"), mod("2"), ""))
	if tr.Category != CatTypeValidation || len(tr.ReferencedInputs) != 1 || !parseType(tr.ReferencedInputs[0].Type).Equals(parseType(optionalMap)) || len(tr.Cases) != 7 {
		t.Fatalf("validation must restore its own variable and sample it once: %s", mustJSON(t, tr))
	}
}

func TestObjectMissingDeclaration(t *testing.T) {
	t.Parallel()
	const before = "output \"out\" { value = var.items }\n"
	const after = "output \"out\" { value = values(var.items) }\n"
	variable := "variable \"items\" {\n type = " + optionalMap + "\n}\n"
	for name, head := range map[string]map[string]string{
		"removed":  {"main.tf": after},
		"unwalked": {"main.tf": after, "variables.tf": variable, "other.tf.json": "{}"},
		"override": {"main.tf": after, "variables.tf": variable, "variables_override.tf.json": "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runPair(t, map[string]string{"main.tf": before, "variables.tf": variable}, head, "")
			if name == "override" {
				checkOverrideRefused(t, r)
				return
			}
			for _, tr := range r.Triggers {
				if deref(tr.Address) == "output.out" {
					if len(tr.Cases) > 0 || tr.Reason == nil {
						t.Errorf("unread declaration: %s", mustJSON(t, tr))
					}
					if name == "removed" && !strings.Contains(deref(tr.Reason), "no declaration at the head") {
						t.Errorf("removed variable: %s", deref(tr.Reason))
					}
					return
				}
			}
			t.Fatal("missing output trigger")
		})
	}
}

func TestObjectDepthIncludesOptional(t *testing.T) {
	t.Parallel()
	for _, n := range []int{18, 19} {
		typ := strings.Repeat("list(", n) + "object({id=optional(string)})" + strings.Repeat(")", n)
		tr := inputTrigger(t, typ, "")
		if n == 18 && len(tr.Cases) == 0 || n == 19 && (len(tr.Cases) != 0 || tr.Reason == nil) {
			t.Errorf("depth %d: %d cases, reason %s", n+2, len(tr.Cases), deref(tr.Reason))
		}
	}
}

func TestObjectTypeByteLimit(t *testing.T) {
	t.Parallel()
	const prefix, suffix = "object({", "=optional(bool)})"
	typ := prefix + strings.Repeat("a", maxExprBytes-len(prefix)-len(suffix)) + suffix
	if tr := inputTrigger(t, typ, ""); len(tr.Cases) == 0 {
		t.Errorf("at the limit: %s", deref(tr.Reason))
	}
	if tr := inputTrigger(t, strings.Replace(typ, "a", "aa", 1), ""); len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "4096 bytes") {
		t.Errorf("over the type limit: %d cases, %s", len(tr.Cases), deref(tr.Reason))
	}
}

// Each input fits by itself. The product repeats the required key for
// several values of the other variable, even with the optional key absent.
func TestObjectCaseBytes(t *testing.T) {
	t.Parallel()
	mod := func(expr string) map[string]string {
		return map[string]string{"main.tf": "variable \"items\" { type = object({" + strings.Repeat("k", 3900) + "=string, flag=optional(bool)}) }\nvariable \"key\" { type = string }\noutput \"out\" { value = " + expr + " }\n"}
	}
	tr := onlyTrigger(t, runPair(t, mod("[var.items,var.key]"), mod(`[var.items,var.key,"b","c","d","e","f","g","h","i"]`), ""))
	if len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "cases exceed") {
		t.Errorf("oversized sweep: %d cases, %s", len(tr.Cases), deref(tr.Reason))
	}
}

func TestMergedCaseBytes(t *testing.T) {
	t.Parallel()
	trigger := func(id string, n int) Trigger {
		return Trigger{Levels: []string{LevelL1}, Cases: []Case{{ID: id, Inputs: map[string]CaseInput{"x": {Value: raw(strings.Repeat("x", n))}}}}}
	}
	a, b := trigger("a", 0), trigger("b", 0)
	overhead := len(raw([]Case{a.Cases[0], b.Cases[0]}))
	n := (maxCaseBytes - overhead) / 2
	a = trigger("a", n)
	b = trigger("b", maxCaseBytes-overhead-n)
	if m, ok := mergeTwo(a, b); !ok || len(m.Cases) != 2 || len(raw(m.Cases)) != maxCaseBytes {
		t.Fatal("merge at the byte limit lost cases")
	}
	b = trigger("b", maxCaseBytes-overhead-n+1)
	if m, ok := mergeTwo(a, b); !ok || len(m.Cases) != 0 || !strings.Contains(deref(m.Reason), "cases exceed") {
		t.Fatal("merge over the byte limit must give no cases and a reason")
	}
	b.Cases[0].Inputs["x"] = CaseInput{Value: json.RawMessage("invalid")}
	if cs, why := boundedCases(b.Cases); len(cs) != 0 || why == "" {
		t.Fatal("an unencodable case needs a refusal")
	}
}

func TestObjectReferenceSweep(t *testing.T) {
	t.Parallel()
	typ := "list(object({x=string}))"
	tr := Trigger{ID: "T-001", Levels: []string{LevelL1}, ContextualRefDetails: []RefDetail{{Text: "aws_test.example.names", Kind: "resource", Type: &typ}}}
	var why string
	tr.Cases, why = (&classifier{}).cases(tr, ".")
	if why != "" || len(tr.Cases) == 0 {
		t.Fatalf("missing object reference cases: %s", why)
	}
	if ts := evalOne(tr, sameLadder(tr)); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete {
		t.Errorf("object reference: %+v", ts)
	}
}

func TestObjectContextRefusalFirst(t *testing.T) {
	t.Parallel()
	mod := func(expr string) map[string]string {
		return map[string]string{"main.tf": `variable "items" {
  type = map(object({flag = optional(bool, true)}))
}
output "out" {
  value = ` + expr + `
}
`}
	}
	tr := onlyTrigger(t, runPair(t, mod("var.items"), mod("merge(var.items, module.other.items)"), ""))
	if len(tr.Cases) > 0 || tr.Limit != LimitNoInputStates || !strings.Contains(deref(tr.Reason), "module.other.items") {
		t.Errorf("contextual refusal: %s", mustJSON(t, tr))
	}
}

// A scalar sample for any never reaches the caller that passes {a=true}.
// Both the old and the new constraint matter, even when the new one is concrete.
func TestObjectOrAnyAtEitherRevision(t *testing.T) {
	t.Parallel()
	const obj = "object({ a = optional(bool), b = optional(bool) })"
	mod := func(typ, attr string) map[string]string {
		if typ != "" {
			typ = "  type = " + typ
		}
		return map[string]string{"main.tf": "variable \"items\" {\n" + typ + "\n}\noutput \"out\" { value = try(var.items." + attr + ", 0) }\n"}
	}
	for _, tc := range []struct{ name, before, after string }{
		{"object to any", obj, "any"},
		{"object to map", obj, "map(string)"},
		{"any to map", "any", "map(string)"},
		{"map any to map", "map(any)", "map(string)"},
		{"map to any", "map(string)", "any"},
		{"any both", "any", "any"},
		{"untyped", "", ""},
		{"map of any", "map(any)", "map(any)"},
		{"tuple of any", "tuple([list(any)])", "tuple([list(any)])"},
		{"any with scalar default", "any\n default = true", "any\n default = true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runPair(t, mod(tc.before, "a"), mod(tc.after, "b"), "")
			for _, tr := range r.Triggers {
				if deref(tr.Address) != "output.out" {
					continue
				}
				if len(tr.Cases) == 0 || tr.Cases[0].ID != "typical" {
					t.Fatalf("missing typical case: %s", mustJSON(t, tr))
				}
				if ts := evalOne(tr, sameLadder(tr)); ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete {
					t.Errorf("object-capable input: %+v", ts)
				}
				return
			}
			t.Fatal("missing output")
		})
	}
}

func TestSetAnyOrderCases(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"set(any)", "set(object({a=optional(any)}))", "set(tuple([list(any)]))", "set(string)"} {
		t.Run(typ, func(t *testing.T) {
			tr := inputTrigger(t, typ, "")
			has := func(id string) bool { return slices.ContainsFunc(tr.Cases, func(c Case) bool { return c.ID == id }) }
			if !has("duplicate") || has("two") != (typ == "set(string)") {
				t.Errorf("set order states: %s", mustJSON(t, tr.Cases))
			}
		})
	}
}

// An override refuses the whole directory before an output gets cases.
func checkOverrideRefused(t *testing.T, r *Report) {
	t.Helper()
	found := false
	for _, tr := range r.Triggers {
		if tr.File != "main.tf" {
			continue
		}
		found = true
		if tr.Category != CatUnclassified || len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "variables_override.tf.json is an override file") {
			t.Errorf("override: %s", mustJSON(t, tr))
		}
	}
	if !found {
		t.Fatal("missing override refusal")
	}
}

// A JSON file can replace the type even when neither declaration changed.
func TestVariableCasesUnreadFile(t *testing.T) {
	t.Parallel()
	const before = `output "out" { value = try(var.items.a, 0) }`
	const after = `output "out" { value = try(var.items.b, 0) }`
	const scalar = `variable "items" { type = string }`
	const obj = `{"variable":{"items":{"type":"object({a=optional(bool), b=optional(bool)})"}}}`
	for name, pair := range map[string][2]map[string]string{
		"unchanged override": {
			{"main.tf": before, "variables.tf": scalar, "variables_override.tf.json": obj},
			{"main.tf": after, "variables.tf": scalar, "variables_override.tf.json": obj},
		},
		"from JSON": {
			{"main.tf": before, "variables.tf.json": obj},
			{"main.tf": after, "variables.tf": scalar},
		},
		"to JSON": {
			{"main.tf": before, "variables.tf": scalar},
			{"main.tf": after, "variables.tf.json": obj},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := runPair(t, pair[0], pair[1], "")
			if name == "unchanged override" {
				checkOverrideRefused(t, r)
				return
			}
			for _, tr := range r.Triggers {
				if deref(tr.Address) != "output.out" {
					continue
				}
				if len(tr.Cases) != 0 || !strings.Contains(deref(tr.Reason), "file that is not read") || strings.Contains(deref(tr.Reason), "no declaration") {
					t.Errorf("got %d cases, reason %q", len(tr.Cases), deref(tr.Reason))
				}
				return
			}
			t.Fatal("missing output trigger")
		})
	}
}

func TestVariableCasesMissingView(t *testing.T) {
	t.Parallel()
	tr := Trigger{ReferencedInputs: []Input{{Name: "items", Type: "string"}}}
	for _, pair := range [][2]*view{{nil, {}}, {{}, nil}} {
		c := classifier{views: map[string][2]*view{".": pair}}
		if cs, why := c.cases(tr, "."); len(cs) != 0 || !strings.Contains(why, "file that is not read") {
			t.Errorf("got %d cases, reason %q", len(cs), why)
		}
	}
}

// When the head stops using a removed scalar, the base still needs its inputs.
func TestRemovedScalarCases(t *testing.T) {
	t.Parallel()
	base := map[string]string{"main.tf": `variable "items" { type = bool }
output "out" { value = var.items }`}
	head := map[string]string{"main.tf": `output "out" { value = false }`}
	for _, tr := range runPair(t, base, head, "").Triggers {
		if deref(tr.Address) != "output.out" {
			continue
		}
		if len(tr.Cases) != 4 ||
			string(tr.Cases[0].Inputs["items"].Value) != "true" ||
			string(tr.Cases[1].Inputs["items"].Value) != "false" ||
			!tr.Cases[2].Inputs["items"].Unknown || !tr.Cases[3].Inputs["items"].Null {
			t.Errorf("base bool cases: %s", mustJSON(t, tr))
		}
		return
	}
	t.Fatal("missing output trigger")
}
