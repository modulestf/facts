package behaviour

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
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
	labelled := func(label, each string) string { return "      and \"" + label + "\" {\n" + inner(each) + "      }\n" }
	escape := "  _ {\n" + static("a") + "  }\n"
	cases := []struct {
		name, base, head string
		attr             string
		want             string // the state with rule planned
		reason           string
	}{
		{"a changed label on the one static block", "  rule \"a\" {}\n", "  rule \"b\" {}\n", "rule", StateCovered, ""},
		{"a changed label on one of two static blocks", "  rule \"a\" {}\n  rule \"x\" {}\n", "  rule \"b\" {}\n  rule \"x\" {}\n", "rule", StateUnverifiable, reasonBlock},
		{"a changed label on a static block inside a block", "  rule {\n    in \"a\" {}\n  }\n", "  rule {\n    in \"b\" {}\n  }\n", "rule.in", StateUnverifiable, reasonBlock},
		{"an empty lifecycle block added", "", "  lifecycle {}\n", "lifecycle", StateUnverifiable, ""},
		{"one dynamic block", dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("2")), "dynamic.rule", StateCovered, ""},
		{"a dynamic block of another type beside it", dyn("rule", "var.a", arg("1")) + dyn("other", "var.a", ""),
			dyn("rule", "var.a", arg("2")) + dyn("other", "var.a", ""), "dynamic.rule", StateCovered, ""},
		{"dynamic added beside a static block", static("a"), static("a") + dyn("rule", "var.a", arg("1")), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"dynamic changed beside a static block", static("a") + dyn("rule", "var.a", arg("1")), static("a") + dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"dynamic changed beside another dynamic block", dyn("rule", "var.a", arg("1")) + dyn("rule", "var.b", ""),
			dyn("rule", "var.a", arg("2")) + dyn("rule", "var.b", ""), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"dynamic removed beside a static block", static("a") + dyn("rule", "var.a", arg("1")), static("a"), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"static removed beside a dynamic block", static("a") + dyn("rule", "var.a", ""), dyn("rule", "var.a", ""), "rule", StateUnverifiable, reasonBlock},
		{"second static removed", static("a") + static("b"), static("a"), "rule", StateUnverifiable, reasonBlock},
		{"static changed beside a dynamic block", static("a") + dyn("rule", "var.a", ""), static("b") + dyn("rule", "var.a", ""), "rule.id", StateUnverifiable, reasonSiblings},
		{"static added beside a dynamic block", dyn("rule", "var.a", ""), static("a") + dyn("rule", "var.a", ""), "rule", StateUnverifiable, reasonBlock},
		{"second static added", static("a"), static("a") + static("b"), "rule", StateUnverifiable, reasonBlock},
		{"static added alone", "", static("a"), "rule", StateCovered, ""},
		{"dynamic added alone", "", dyn("rule", "[1]", arg("1")), "dynamic.rule", StateCovered, ""},
		{"dynamic added alone, an input decides it", "", dyn("rule", "var.a", arg("1")), "dynamic.rule", StateUnverifiable, reasonNotShown},
		{"dynamic in place of the static block", static("a"), dyn("rule", "var.a", arg("1")), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"first of two dynamic blocks removed", dyn("rule", "var.a", arg("1")) + dyn("rule", "var.b", ""), dyn("rule", "var.b", ""),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"second of two dynamic blocks removed", dyn("rule", "var.b", "") + dyn("rule", "var.a", arg("1")), dyn("rule", "var.b", ""),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block in the escape block", escape + dyn("rule", "var.a", arg("1")), escape + dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"the escape block at the head alone", dyn("rule", "var.a", arg("1")), escape + dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block added beside a changed dynamic block", dyn("rule", "var.a", arg("1")), static("a") + dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block changed and a second added", static("a"), static("b") + static("c"), "rule", StateUnverifiable, reasonBlock},
		{"a static block changed and a second removed", static("a") + static("b"), static("c"), "rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block removed and an outer argument changed", dyn("rule", "var.a", arg("1")+inner("var.a")), dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block that holds a dynamic one added to the content", dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("1")+wrapped("var.a")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block changed under a changed label", dyn("rule", "var.a", labelled("x", "var.a")), dyn("rule", "var.a", labelled("y", "var.b")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block the same under a changed label", dyn("rule", "var.a", labelled("x", "var.a")), dyn("rule", "var.a", labelled("y", "var.a")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block moved between static siblings two levels down", dyn("rule", "var.a", "      or {\n"+wrapped("var.a")+"      and {\n      }\n      }\n"),
			dyn("rule", "var.a", "      or {\n      and {\n      }\n"+wrapped("var.a")+"      }\n"), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block moved across a static block of its type", dyn("rule", "var.a", inner("var.a")+"      filter {}\n"),
			dyn("rule", "var.a", "      filter {}\n"+inner("var.a")), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"a dynamic block moved between two static blocks of the resource", "  rule {\n" + inner("var.a") + "  }\n  rule {}\n", "  rule {}\n  rule {\n" + inner("var.a") + "  }\n",
			"rule.dynamic.filter", StateUnverifiable, reasonBlock},
		{"a static block removed inside a static block, beside a dynamic one of its type", "  rule {\n    filter {}\n" + inner("var.a") + "  }\n", "  rule {\n" + inner("var.a") + "  }\n",
			"rule.filter", StateUnverifiable, reasonBlock},
		{"a static block removed inside a static block, beside a second static one", "  rule {\n    filter {}\n    filter {}\n  }\n", "  rule {\n    filter {}\n  }\n",
			"rule.filter", StateUnverifiable, reasonBlock},
		{"the escape block at the base alone", escape + dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("2")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block moved between two static siblings", dyn("rule", "var.a", wrapped("var.a")+"      and {\n      }\n"),
			dyn("rule", "var.a", "      and {\n      }\n"+wrapped("var.a")), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block inside a static block added", static("a"), "  rule {\n    id = \"a\"\n    and {}\n  }\n", "rule.and", StateUnverifiable, reasonBlock},
		{"a static block inside a static block removed", "  rule {\n    id = \"a\"\n    and {}\n  }\n", static("a"), "rule.and", StateUnverifiable, reasonBlock},

		{"two inner dynamic blocks changed", dyn("rule", "var.a", inner("var.a")+inner("var.b")), dyn("rule", "var.a", inner("var.b")+inner("var.a")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an inner dynamic block and an outer argument changed", dyn("rule", "var.a", arg("1")+inner("var.a")), dyn("rule", "var.a", arg("2")+inner("var.b")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"one inner dynamic block changed", dyn("rule", "var.a", inner("var.a")), dyn("rule", "var.a", inner("var.b")),
			"dynamic.rule.dynamic.filter", StateUnverifiable, reasonBlock},
		{"an inner dynamic block changed in a static block of the content", dyn("rule", "var.a", wrapped("var.a")), dyn("rule", "var.a", wrapped("var.b")),
			"dynamic.rule.and.dynamic.filter", StateUnverifiable, reasonBlock},
		{"an inner dynamic block moved into a static block", dyn("rule", "var.a", inner("var.a")), dyn("rule", "var.a", wrapped("var.a")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"an added dynamic block that holds one", "", dyn("rule", "var.a", inner("var.a")), "dynamic.rule", StateUnverifiable, reasonBlock},
		{"a static block that holds an added one", static("a"), "  rule {\n    id = \"a\"\n" + inner("var.a") + "  }\n",
			"rule.dynamic.filter", StateUnverifiable, reasonBlock},
		{"an added static block that holds one", "", "  rule {\n" + inner("var.a") + "  }\n", "rule", StateUnverifiable, reasonBlock},
		{"an outer argument beside an unchanged inner dynamic block", dyn("rule", "var.a", arg("1")+inner("var.a")), dyn("rule", "var.a", arg("2")+inner("var.a")),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a dynamic block moved across a static one", static("a") + dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("1")) + static("a"),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a dynamic block moved across a static one, and the static one edited", static("a") + dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("1")) + static("b"),
			"dynamic.rule", StateUnverifiable, reasonBlock},
		{"a dynamic block moved across a static one inside a static block", "  rule {\n    filter {}\n" + inner("var.a") + "  }\n", "  rule {\n" + inner("var.a") + "    filter {}\n  }\n",
			"rule.dynamic.filter", StateUnverifiable, reasonBlock},
		{"a dynamic block moved across the escape block", escape + dyn("rule", "var.a", arg("1")), dyn("rule", "var.a", arg("1")) + escape,
			"dynamic.rule", StateUnverifiable, reasonBlock},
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

// TestSiblingEvidence: when var.a is "first" the set already contains
// both values. With any other input the same edit removes "first".
func TestSiblingEvidence(t *testing.T) {
	t.Parallel()
	const (
		first      = "  rule { id = \"first\" }\n"
		second     = "  rule { id = \"second\" }\n"
		input      = "  rule { id = var.a }\n"
		dynamic    = "  dynamic \"rule\" {\n    for_each = var.a\n    content { id = rule.value }\n  }\n"
		dynLiteral = "  dynamic \"rule\" {\n    for_each = [1]\n    content { id = 1 }\n  }\n"
		escape     = "  _ {\n" + input + "  }\n"
	)
	outer := func(s string) string { return "  rule {\n" + strings.ReplaceAll(s, "rule", "inner") + "  }\n" }
	content := func(s string) string {
		return "  dynamic \"rule\" {\n    for_each = [1]\n    content {\n" + strings.ReplaceAll(s, "rule", "inner") + "    }\n  }\n"
	}
	labeled := func(s string) string { return strings.Replace(s, "rule", `rule "b"`, 1) }
	const other = "  rule \"a\" { id = var.a }\n"
	for _, c := range []struct{ name, mode, base, head, attr, reason string }{
		{"set", "set", input + second + first, input + second + second, "rule.id", reasonSiblings},
		{"no schema", "", input + first, input + second, "rule.id", reasonSiblings},
		{"list", "list", input + first, input + second, "rule.id", ""},
		{"map", "map", other + labeled(first), other + labeled(second), "rule.id", ""},
		{"escape at base", "", escape + first, second, "rule.id", reasonSiblings},
		{"escape at head", "", first, escape + second, "rule.id", reasonSiblings},
		{"two constants", "set", first + second, second + second, "rule.id", ""},
		{"two constants without schema", "", first + second, second + second, "rule.id", ""},
		{"dynamic sibling", "set", dynamic + first, dynamic + second, "rule.id", reasonSiblings},
		{"dynamic sibling in list", "list", dynamic + first, dynamic + second, "rule.id", ""},
		{"dynamic only at base", "set", dynamic + first, second, "rule.id", reasonSiblings},
		{"dynamic only at head", "set", first, dynamic + second, "rule.id", reasonSiblings},
		{"caller only at base", "set", first + input, second, "rule.id", reasonSiblings},
		{"caller only at head", "set", first, second + input, "rule.id", reasonSiblings},
		{"inner set", "list", outer(input + first), outer(input + second), "rule.inner.id", reasonSiblings},
		{"inner list", "set", outer(input + first), outer(input + second), "rule.inner.id", ""},
		{"outer set", "set", outer(first) + outer(input), outer(second) + outer(input), "rule.inner.id", reasonSiblings},
		{"inner dynamic", "set", first + outer(dynLiteral), second + outer(dynLiteral), "rule.id", reasonSiblings},
		{"null remains unshown", "set", first + input, "  rule { id = null }\n" + input, "rule.id", reasonBlockArg},
		{"unchanged inner set", "list", content(input + first + "  other { n = 1 }\n"), content(input + first + "  other { n = 2 }\n"), "dynamic.rule", ""},
		{"dynamic content", "list", content(input + first), content(input + second), "dynamic.rule", reasonSiblings},
		{"dynamic content list", "set", content(input + first), content(input + second), "dynamic.rule", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			sch := ""
			if c.mode != "" {
				inner := "list"
				if c.mode == "list" {
					inner = "set"
				}
				sch = writeJSON(t, "schema.json", fmt.Sprintf(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/a":{
					"resource_schemas":{"a_b":{"version":0,"block":{"block_types":{"rule":{"nesting_mode":"%s","block":{
					"block_types":{"inner":{"nesting_mode":"%s","block":{}}}}}}}}}}}}`, c.mode, inner))
			}
			tree := func(s string) map[string]string {
				return map[string]string{"main.tf": evidenceVars + "resource \"a_b\" \"c\" {\n" + s + "}\n"}
			}
			r := runPair(t, tree(c.base), tree(c.head), sch)
			tr := find(t, r, "main.tf", "a_b.c", c.attr)
			got := stateByID(evalWith(t, r, ladder(t, "", evidenceCoverage)), tr.ID)
			want := StateCovered
			if c.reason != "" {
				want = StateUnverifiable
			}
			if deref(tr.Reason) != c.reason || got.State != want {
				t.Errorf("got %s (%s), want reason %q", got.State, got.Reason, c.reason)
			}
			if c.mode == "list" && c.attr == "rule.id" {
				head := tree(c.head)
				head["versions.tf"] = "terraform {\n  required_providers {\n    a = { source = \"hashicorp/a\", version = \"1.0.0\" }\n  }\n}\n"
				r = runPair(t, tree(c.base), head, sch)
				if deref(find(t, r, "main.tf", "a_b.c", c.attr).Reason) != reasonSiblings {
					t.Error("trusted a list after the provider requirement changed")
				}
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
	if !tr.ForEachOnly || !slices.Equal(tr.Levels, []string{LevelL1}) || strings.Contains(deref(tr.Reason), reasonBlock) {
		t.Errorf("got %s", mustJSON(t, tr))
	}
}

// TestOverrideFileRefusesDirectory: an unchanged override file of any kind
// replaces the blocks the .tf files hold, so no trigger places their change.
func TestOverrideFileRefusesDirectory(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{
		"override.tf": true, "a_override.tf": true, "override.tf.json": true, "a_override.tf.json": true, "override.tofu": true, "a_override.tofu.json": true,
		"myoverride.tf.json": false, "other.tf.json": false, ".override.tf.json": false, ".a_override.tf": false, "override.json": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := "{}"
			if !strings.HasSuffix(name, ".json") {
				body = ""
			}
			tree := func(v string) map[string]string {
				return map[string]string{name: body, "main.tf": "resource \"a_b\" \"c\" {\n  dynamic \"rule\" {\n    for_each = [1]\n    content {\n      id = " + v + "\n    }\n  }\n}\n"}
			}
			r := runPair(t, tree("1"), tree("2"), "")
			// Beside a JSON file the bytes of main.tf have a trigger too.
			placed := slices.ContainsFunc(r.Triggers, func(tr Trigger) bool { return tr.Address != nil })
			if len(r.Triggers) == 0 || r.Inert || placed == refused {
				t.Errorf("want refused %v: %s", refused, mustJSON(t, r))
			}
		})
	}
}

// TestBlockOrder: a move that changes no order across blocks of one type
// stays inert, and provisioners of two types run in the order written.
func TestBlockOrder(t *testing.T) {
	t.Parallel()
	rule, other := "  rule {}\n", "  dynamic \"other\" {\n    for_each = [1]\n    content {}\n  }\n"
	local, remote := "  provisioner \"local-exec\" {\n    command = \"a\"\n  }\n", "  provisioner \"file\" {\n    source = \"a\"\n  }\n"
	tree := func(body string) map[string]string {
		return map[string]string{"main.tf": "resource \"a_b\" \"c\" {\n" + body + "}\n"}
	}
	if r := runPair(t, tree(rule+other), tree(other+rule), ""); !r.Inert || len(r.Triggers) != 0 {
		t.Errorf("blocks of two types: %s", mustJSON(t, r))
	}
	r := runPair(t, tree(local+remote), tree(remote+local), "")
	if len(r.Triggers) != 1 || r.Inert || deref(r.Triggers[0].Reason) != reasonApplyTime || len(r.Triggers[0].Levels) != 0 || *r.Triggers[0].Line != 2 {
		t.Errorf("provisioners: %s", mustJSON(t, r))
	}
	// A block added in front has its own trigger and no second one.
	dyn := "  dynamic \"rule\" {\n    for_each = [1]\n    content {}\n  }\n"
	if r := runPair(t, tree(rule), tree(dyn+rule), ""); len(r.Triggers) != 1 {
		t.Errorf("an added block: %s", mustJSON(t, r))
	}
	// So do the block that is gone and the one in its place.
	if r := runPair(t, tree(rule), tree(dyn), ""); len(r.Triggers) != 2 {
		t.Errorf("a block of the other kind: %s", mustJSON(t, r))
	}
	// An added "_" block has its own trigger and moves nothing.
	if r := runPair(t, tree(rule+dyn), tree("  _ {}\n"+rule+dyn), ""); len(r.Triggers) != 1 {
		t.Errorf("an added escape block: %s", mustJSON(t, r))
	}
	// The line is the first block that changed place.
	r = runPair(t, tree(rule+rule+dyn), tree(rule+dyn+rule), "")
	if len(r.Triggers) != 1 || *r.Triggers[0].Line != 3 {
		t.Errorf("the line: %s", mustJSON(t, r))
	}
}

// TestBlockOrderLinear: each block is listed once, whatever the number of
// block types and "_" blocks.
func TestBlockOrderLinear(t *testing.T) {
	t.Parallel()
	const n = 100
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "t%d {}\n_ {}\n", i)
	}
	f, diags := hclsyntax.ParseConfig([]byte(b.String()), "", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	order, escapes := blockOrder(f.Body.(*hclsyntax.Body))
	listed := 0
	for _, ps := range order {
		listed += len(ps)
	}
	if listed != n || escapes != n {
		t.Errorf("%d blocks listed, %d escapes, want %d each", listed, escapes, n)
	}
}

// A required string is not a promise that the provider uses its exact
// spelling to identify a set element. Even Terraform normalizes Unicode.
func TestSetSiblingStrings(t *testing.T) {
	t.Parallel()
	sch := writeJSON(t, "schema.json", `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/a":{
		"resource_schemas":{"a_b":{"version":0,"block":{"block_types":{"rule":{"nesting_mode":"list","block":{
		"block_types":{"condition":{"nesting_mode":"set","block":{"attributes":{
			"variable":{"type":"string","required":true},"values":{"type":["list","string"],"required":true}
		}}}}}}}}}}}}}`)
	for _, c := range []struct{ name, left, right string }{
		{"normalized by Terraform", `Cafe\u0301`, `Caf\u00e9`},
		{"case folded by a provider", "SourceIp", "sourceip"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tree := func(value string) map[string]string {
				return map[string]string{"main.tf": evidenceVars + fmt.Sprintf(`resource "a_b" "c" {
  rule {
    condition {
      variable = "%s"
      values   = [var.a]
    }
    condition {
      variable = "%s"
      values   = ["%s"]
    }
  }
}
`, c.left, c.right, value)}
			}
			r := runPair(t, tree("old"), tree("new"), sch)
			tr := find(t, r, "main.tf", "a_b.c", "rule.condition.values")
			got := stateByID(evalWith(t, r, ladder(t, "", evidenceCoverage)), tr.ID)
			if got.State != StateUnverifiable || deref(tr.Reason) != reasonSiblings {
				t.Errorf("got %s (%s), want refusal for possible set merging", got.State, got.Reason)
			}
		})
	}
}
