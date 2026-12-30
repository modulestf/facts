package behaviour

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// evalFuncs are the functions the expressions of these tests call. coalesce
// skips an empty string, as Terraform's own does.
var evalFuncs = map[string]function.Function{
	"lower": stdlib.LowerFunc, "substr": stdlib.SubstrFunc, "regexall": stdlib.RegexAllFunc, "length": stdlib.LengthFunc,
	"reverse": stdlib.ReverseListFunc, "contains": stdlib.ContainsFunc, "tolist": stdlib.MakeToFunc(cty.List(cty.DynamicPseudoType)),
	"coalesce": function.New(&function.Spec{
		VarParam: &function.Parameter{Name: "vals", Type: cty.DynamicPseudoType, AllowNull: true, AllowUnknown: true},
		Type: func(args []cty.Value) (cty.Type, error) {
			return args[0].Type(), nil
		},
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			for _, a := range args {
				if !a.IsKnown() {
					return cty.UnknownVal(a.Type()), nil
				}
				if !a.IsNull() && !a.RawEquals(cty.StringVal("")) {
					return a, nil
				}
			}
			return cty.NilVal, fmt.Errorf("no value")
		},
	}),
}

// evalText is the value of an expression, or "error".
func evalText(t *testing.T, text string, vars map[string]cty.Value) string {
	t.Helper()
	e, diags := hclsyntax.ParseExpression([]byte(text), "", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("%s: %s", text, diags)
	}
	v, diags := e.Value(&hcl.EvalContext{Variables: map[string]cty.Value{"var": cty.ObjectVal(vars)}, Functions: evalFuncs})
	if diags.HasErrors() {
		return "error"
	}
	// A ladder record says that a value is unknown and nothing more of it.
	v, err := cty.Transform(v, func(_ cty.Path, x cty.Value) (cty.Value, error) {
		if !x.IsKnown() {
			return cty.UnknownVal(x.Type()), nil
		}
		return x, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%#v", v)
}

// sweepSilent reports that no case of tr shows a difference between its two
// texts, evaluated with the case's own inputs.
func sweepSilent(t *testing.T, tr Trigger) bool {
	t.Helper()
	return !slices.ContainsFunc(tr.Cases, func(c Case) bool {
		vars := map[string]cty.Value{}
		for _, in := range tr.ReferencedInputs {
			ty, ci := parseType(in.Type), c.Inputs[in.Name]
			switch {
			case ci.Unknown:
				vars[in.Name] = cty.UnknownVal(ty)
			case ci.Null:
				vars[in.Name] = cty.NullVal(ty)
			default:
				v, err := ctyjson.Unmarshal(ci.Value, ty)
				if err != nil {
					t.Fatal(err)
				}
				if len(ci.UnknownElements) > 0 { // one element, unknown
					if ty.IsMapType() {
						v = cty.MapVal(map[string]cty.Value{"k": cty.UnknownVal(ty.ElementType())})
					} else {
						v = cty.ListVal([]cty.Value{cty.UnknownVal(ty.ElementType())})
					}
				}
				vars[in.Name] = v
			}
		}
		b, h := evalText(t, *tr.BaseExpr, vars), evalText(t, *tr.HeadExpr, vars)
		return b != h
	})
}

// outputPair is a module whose one output changes from base to head.
func outputPair(t *testing.T, vars map[string]string, base, head string) Trigger {
	t.Helper()
	mod := func(v string) map[string]string {
		var b strings.Builder
		for name, typ := range vars {
			fmt.Fprintf(&b, "variable %q {\n  type = %s\n}\n", name, typ)
		}
		return map[string]string{"variables.tf": b.String(), "main.tf": "output \"o\" {\n  value = " + v + "\n}\n"}
	}
	return onlyTrigger(t, runPair(t, mod(base), mod(head), ""))
}

// Each pair differs for the witness and for no case of the sweep, so the
// silent sweep must not verify it.
func TestSilentSweepUnverifiable(t *testing.T) {
	t.Parallel()
	s := cty.StringVal
	list := func(v ...string) cty.Value {
		out := make([]cty.Value, 0, len(v))
		for _, x := range v {
			out = append(out, s(x))
		}
		return cty.ListVal(out)
	}
	str := map[string]string{"x": "string"}
	str2 := map[string]string{"x": "string", "y": "string"}
	for name, tc := range map[string]struct {
		vars       map[string]string
		base, head string
		witness    map[string]cty.Value
	}{
		"two inputs past the cap": {map[string]string{"x": "string", "y": "string", "l": "list(string)"},
			`var.x == "p" && var.y == "q" ? ["r"] : var.l`, `var.x == "p" && var.y == "q" ? ["s"] : var.l`,
			map[string]cty.Value{"x": s("p"), "y": s("q"), "l": list("z")}},
		"an order state in one branch": {map[string]string{"on": "bool", "l": "list(string)"},
			`var.on ? tolist(["z"]) : var.l`, `var.on ? tolist(["z"]) : tolist(reverse(var.l))`,
			map[string]cty.Value{"on": cty.False, "l": list("a", "b")}},
		"a substr limit":           {str, `substr(var.x, 0, 63)`, `substr(var.x, 0, 80)`, map[string]cty.Value{"x": s(strings.Repeat("z", 70))}},
		"a regex pattern":          {str, `length(regexall("^[a-z]+$", var.x)) > 0`, `length(regexall("^[a-z0-9]+$", var.x)) > 0`, map[string]cty.Value{"x": s("a1")}},
		"letter case":              {str, `var.x == null ? "" : var.x`, `var.x == null ? "" : lower(var.x)`, map[string]cty.Value{"x": s("A")}},
		"a number past a limit":    {map[string]string{"x": "number"}, `var.x > 10 ? "a" : "b"`, `var.x > 10 ? "c" : "b"`, map[string]cty.Value{"x": cty.NumberIntVal(11)}},
		"a number below zero":      {map[string]string{"x": "number"}, `var.x == null ? false : var.x > 0`, `var.x == null ? false : var.x != 0`, map[string]cty.Value{"x": cty.NumberIntVal(-1)}},
		"the sample as a literal":  {str, `var.x == "a" ? 1 : 2`, `var.x == "a" ? 1 : var.x == "" || var.x == null ? 2 : 3`, map[string]cty.Value{"x": s("p")}},
		"two inputs, one sample":   {str2, `coalesce(var.x, "q") != "q" && coalesce(var.y, "q") != "q" ? var.x : ""`, `coalesce(var.x, "q") != "q" && coalesce(var.y, "q") != "q" ? var.y : ""`, map[string]cty.Value{"x": s("p"), "y": s("r")}},
		"two inputs in a template": {str2, `"${var.x}${var.y}"`, `"${var.y}${var.x}"`, map[string]cty.Value{"x": s("p"), "y": s("q")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := outputPair(t, tc.vars, tc.base, tc.head)
			if len(tr.Cases) == 0 || !sweepSilent(t, tr) {
				t.Fatalf("the sweep has %d cases and shows the difference", len(tr.Cases))
			}
			if evalText(t, tc.base, tc.witness) == evalText(t, tc.head, tc.witness) {
				t.Fatal("the witness shows no difference")
			}
			ts := evalTrigger(tr, sameLadder(tr), nil, nil, nil, false)
			if ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete {
				t.Errorf("%s (%s)", ts.State, ts.Reason)
			}
		})
	}
}

// A trigger that selects more levels than L1 is held to the same: each level
// ran and is silent, the example's plan covers the change, and one input past
// every case still tells the two sides apart.
func TestSilentSweepOtherLevels(t *testing.T) {
	t.Parallel()
	limit := [2]string{`var.x > 10 ? 1 : 0`, `var.x > 10 ? 2 : 0`}
	for name, tc := range map[string]struct {
		typ, attr string
		text      [2]string
		witness   cty.Value
		cat       string // a category of the trigger
		levels    []string
	}{
		"a count":             {"number", "count", limit, cty.NumberIntVal(11), CatCountForEach, []string{LevelL1, LevelL2}},
		"a resource argument": {"number", "size", limit, cty.NumberIntVal(11), CatUnknownPropagation, []string{LevelL1, LevelL3}},
		// The plan level refuses a function by itself; the reason is taken out
		// below, so the sweep alone has to stop it.
		"merged with a plan": {"string", "size", [2]string{`[substr(var.x, 0, 63)]`, `[substr(var.x, 0, 80)]`}, cty.StringVal(strings.Repeat("z", 70)),
			CatUnknownPropagation, []string{LevelL1, LevelL3, LevelL4}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mod := func(v string) map[string]string {
				return map[string]string{"main.tf": "variable \"x\" {\n  type = " + tc.typ + "\n}\nresource \"aws_x\" \"r\" {\n  " + tc.attr + " = " + v + "\n}\n"}
			}
			tr := onlyTrigger(t, runPair(t, mod(tc.text[0]), mod(tc.text[1]), ""))
			if !slices.Equal(tr.Levels, tc.levels) || tr.Category != tc.cat && !slices.Contains(tr.AlsoCategories, tc.cat) || len(tr.Cases) == 0 || !sweepSilent(t, tr) {
				t.Fatalf("%s %v at %v, %d cases", tr.Category, tr.AlsoCategories, tr.Levels, len(tr.Cases))
			}
			witness := map[string]cty.Value{"x": tc.witness}
			if evalText(t, *tr.BaseExpr, witness) == evalText(t, *tr.HeadExpr, witness) {
				t.Fatal("the witness shows no difference")
			}
			tr.Reason = nil
			l := sameLadder(tr)
			l.Coverage = Coverage{Class: "complete", Examples: []CoverageExample{{Dir: ".", Head: "planned", Addresses: []string{"aws_x.r"},
				Attributes: map[string][]string{"aws_x.r": {tc.attr}}}}}
			ts := evalTrigger(tr, l, nil, nil, nil, false)
			if ts.State != StateUnverifiable || ts.Complete == nil || *ts.Complete || ts.Reason != reasonDiffers {
				t.Errorf("%s (%s)", ts.State, ts.Reason)
			}
			// The same text is decided at every level it selects.
			tr.HeadExpr = tr.BaseExpr
			if ts := evalTrigger(tr, l, nil, nil, nil, false); ts.State == StateUnverifiable || !*ts.Complete {
				t.Errorf("the same text: %s (%s)", ts.State, ts.Reason)
			}
		})
	}
}

// The same text is all a sweep decides.
// Each other pair here is one that sampled inputs do not tell apart and some
// input, conversion, failure or sensitive mark does.
func TestInconclusive(t *testing.T) {
	t.Parallel()
	mod := func(tr Trigger) Trigger { tr.ChangeKind = cmp.Or(tr.ChangeKind, KindModified); return tr }
	for name, tr := range map[string]Trigger{
		"the same text": {BaseExpr: new(`lower(var.x)`), HeadExpr: new(`lower( var.x )`)},
	} {
		if why := inconclusive(mod(tr)); why != "" {
			t.Errorf("%s: %s", name, why)
		}
	}
	for name, tr := range map[string]Trigger{
		"a string for a bool":         {BaseExpr: new(`coalesce(var.s, "false") ? 1 : 2`), HeadExpr: new(`coalesce(var.s, "false") ? 3 : 2`)},
		"a tuple beside a set":        {BaseExpr: new(`var.on ? [var.s, "p"] : var.l`), HeadExpr: new(`var.on ? ["p", var.s] : var.l`)},
		"a null attribute":            {BaseExpr: new(`length(data.aws_x.y.names) > 0`), HeadExpr: new(`length(data.aws_x.y.names) != 0`)},
		"unknown but not null":        {BaseExpr: new(`var.b != null`), HeadExpr: new(`var.b != null && (var.b || !var.b)`)},
		"an argument that fails":      {BaseExpr: new(`false`), HeadExpr: new(`contains([], ["p"][var.n > 10 ? 1 : 0])`)},
		"a long number":               {BaseExpr: new(`2`), HeadExpr: new(`var.n == ` + strings.Repeat("7", 71) + ` ? 1 : 2`)},
		"a sensitive mark":            {BaseExpr: new(`true`), HeadExpr: new(`var.b || true`)},
		"two literals":                {BaseExpr: new(`"p"`), HeadExpr: new(`"q"`)},
		"locals in place":             {Inlined: true, BaseExpr: new(`(1)`), HeadExpr: new(`1`)},
		"a type":                      {Category: CatTypeValidation, Address: new("var.x"), Attribute: new("type"), BaseExpr: new("any"), HeadExpr: new("string")},
		"the same text, another type": {BaseExpr: new("var.b"), HeadExpr: new("var.b"), ReferencedInputs: []Input{{Name: "b", Type: "bool", TypeChanged: true}}},
		"a new local":                 {ChangeKind: KindAdded, Category: CatLocalsOutputs, Address: new("local.a"), HeadExpr: new(`lower(var.x)`)},
		"a new output":                {ChangeKind: KindAdded, Category: CatLocalsOutputs, Address: new("output.o"), Attribute: new("value"), HeadExpr: new(`var.x`)},
		"sensitive added":             {ChangeKind: KindAdded, Category: CatLocalsOutputs, Address: new("output.o"), Attribute: new("sensitive"), HeadExpr: new("true")},
		"depends_on added":            {ChangeKind: KindAdded, Category: CatLocalsOutputs, Address: new("output.o"), Attribute: new("depends_on"), HeadExpr: new("[aws_x.y]")},
		"an argument added":           {ChangeKind: KindAdded, Category: CatUnclassified, Address: new("aws_x.y"), Attribute: new("value"), HeadExpr: new("var.x")},
		"an output removed":           {ChangeKind: KindRemoved, Category: CatLocalsOutputs, Address: new("output.o"), Attribute: new("value"), BaseExpr: new("var.x")},
		"a new value left out":        {ChangeKind: KindAdded, Category: CatLocalsOutputs, Address: new("local.a")},
		"a side left out":             {BaseExpr: new("var.x")},
		"both left out":               {},
		"two texts that do not parse": {BaseExpr: new("("), HeadExpr: new("(")},
	} {
		if inconclusive(mod(tr)) != reasonDiffers {
			t.Errorf("%s is conclusive", name)
		}
	}
}

// A sweep that shows a difference lists it and is not complete, so neither a
// finding that explains it nor claims that state both its sides decide the
// trigger: another branch, past every case, may differ too.
func TestDifferenceShownBesideOneMissed(t *testing.T) {
	t.Parallel()
	tr := outputPair(t, map[string]string{"x": "number"}, `var.x == 0 ? "old" : (var.x > 10 ? "keep" : "same")`, `var.x == 0 ? "new" : (var.x > 10 ? "drop" : "same")`)
	tr.ID = "T-001"
	i := slices.IndexFunc(tr.Cases, func(c Case) bool { return string(c.Inputs["x"].Value) == "0" })
	if i < 0 || slices.ContainsFunc(tr.Cases, func(c Case) bool { return string(c.Inputs["x"].Value) == "11" }) {
		t.Fatalf("cases %s", mustJSON(t, tr.Cases))
	}
	l := sameLadder(tr)
	o := l.Runs[0].Observations
	o.Head = slices.Clone(o.Head)
	o.Base[i].Value, o.Head[i].Value = raw("old"), raw("new")
	ts := Evaluate(&Report{Triggers: []Trigger{tr}}, l, nil, nil).Triggers[0]
	if ts.State != StateUnverifiable || *ts.Complete || len(ts.Changes) != 1 || len(ts.Outstanding) != 1 || ts.EvidenceDigest == "" ||
		!strings.Contains(ts.Reason, "no verified claim states both sides") || !strings.HasSuffix(ts.Reason, reasonDiffers) {
		t.Errorf("%+v, complete %v", ts, *ts.Complete)
	}
	in := map[string]json.RawMessage{"x": raw(0)}
	claims := []Claim{{ClaimID: "C-1", PredicateType: PredExprEquals, Node: tr.ID, Revision: "base", Inputs: in, Expected: raw("old")},
		{ClaimID: "C-2", PredicateType: PredExprEquals, Node: tr.ID, Revision: "head", Inputs: in, Expected: raw("new")}}
	ts = Evaluate(&Report{Triggers: []Trigger{tr}}, l, claims, nil).Triggers[0]
	if ts.State != StateUnverifiable || *ts.Complete || len(ts.Changes) != 1 || !ts.Changes[0].Explained || ts.Reason != reasonDiffers {
		t.Errorf("explained: %+v, complete %v", ts, *ts.Complete)
	}
}

// The report says when a variable has another type at the base.
func TestInputTypeChanged(t *testing.T) {
	t.Parallel()
	mod := func(typ, v string) map[string]string {
		return map[string]string{"variables.tf": "variable \"b\" {\n" + typ + "}\nvariable \"c\" {\n  type = string\n}\n", "main.tf": "output \"o\" {\n  value = " + v + "\n}\n"}
	}
	for name, tc := range map[string]struct {
		base, head string
		want       bool
	}{
		"narrowed":                {"  type = string\n", "  type = bool\n", true},
		"given one":               {"", "  type = bool\n", true},
		"laid out":                {"  type = bool\n", "  type   =  bool\n", false},
		"laid out over lines":     {"  type = object({ a = string, b = bool })\n", "  type = object({\n    a = string, # the a\n    b = bool\n  })\n", false},
		"changed after a comment": {"  type = object({ # c\n    a = string })\n", "  type = object({ # c\n    a = bool })\n", true},
		"any written out":         {"", "  type = any\n", false},
	} {
		r := runPair(t, mod(tc.base, `[var.b, var.c]`), mod(tc.head, `[var.c, var.b]`), "")
		i := slices.IndexFunc(r.Triggers, func(tr Trigger) bool { return str(tr.Address) == "output.o" })
		if i < 0 {
			t.Fatalf("%s: categories %v", name, categories(r))
		}
		in := r.Triggers[i].ReferencedInputs
		if len(in) != 2 || in[0].TypeChanged != tc.want || in[1].TypeChanged {
			t.Errorf("%s: %+v", name, in)
		}
	}
}
