package facts

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// evalBombs are expressions the evaluator would take minutes or gigabytes
// for. Constant refuses each by its syntax.
var evalBombs = map[string]string{
	"nested for directives":  `"` + strings.Repeat("%{for i in [1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1]}", 12) + "x" + strings.Repeat("%{endfor}", 12) + `"`,
	"nested for expressions": strings.Repeat("[for i in [1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1] : ", 12) + "1" + strings.Repeat("]", 12),
	"a printed product":      `"a${` + strings.Repeat("1e250*", 20000) + `1}"`,
	"a negated string":       `"a${-"1e300000000"}"`,
	"a string in a sum":      `"a${"1e300000000" + 0}"`,
	"a string in a product":  `"a${"1e30000000" * 1}"`,
	"a joined product":       `"a${"1e3000${"0000"}" * 1}"`,
	"a joined string":        `"a${-"1e3${"00000000"}"}"`,
	"nested if directives":   `"` + strings.Repeat("%{if true}", 5000) + strings.Repeat("x", 1<<20) + strings.Repeat("%{endif}", 5000) + `"`,
}

// numberBombs would hang the evaluator too. The parser limits refuse a file
// that holds one, so Constant never sees it.
var numberBombs = map[string]string{
	"a printed number":       `"a${1e300000000}"`,
	"a printed small number": `"a${1e-300000000}"`,
	"a remainder":            `1e300000000 % 7`,
	"an index":               `"a${{}[1e300000000]}"`,
}

// notEvaluated fails the test when f takes longer than an evaluation of a literal
// ever does.
func notEvaluated(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the expression was evaluated")
	}
}

func parseTestExpr(t *testing.T, src string) hclsyntax.Expression {
	t.Helper()
	e, diags := hclsyntax.ParseExpression([]byte(src), "", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("%s: %s", src, diags)
	}
	return e
}

func TestConstant(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]bool{
		`"a"`: true, `1`: true, `-1.5`: true, `true`: true, `!true`: true, `null`: true, `("a")`: true,
		`"a${"b"}"`: true, `"${"b"}"`: true, `"$${x}"`: true, `"n${10}"`: true, "<<-EOT\n  a\nEOT\n": true,
		`["a", 1]`: true, `{ a = 1, "b" = [2], ("c") = 3 }`: true,
		`var.a`: false, `"${var.a}"`: false, `upper("a")`: false, `[var.a]`: false, `{ (var.a) = 1 }`: false,
		`[for i in [1] : i]`: false, `[1][*]`: false, `[1][0]`: false, `{ a = 1 }.a`: false,
		`true ? 1 : 2`: true, `"a" == "b" ? 1 : 2`: true, `1 != 2`: true, `"%{if true}a%{endif}"`: true,
		`"%{if true}a%{if false}b%{endif}%{endif}"`: true, `"12e45678"`: true, `-1e250`: true,
		`1 + 1`: false, `2 * 3`: false, `1 / 3`: false, `7 % 2`: false, `1 < 2`: false, `true && true`: false,
		`-(1)`: false, `- -1`: false, `-"1"`: false, `-true`: false,
	} {
		if _, ok := Constant(parseTestExpr(t, src)); ok != want {
			t.Errorf("Constant(%s) is %v, want %v", src, ok, want)
		}
	}
	for name, src := range evalBombs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := parseTestExpr(t, src)
			notEvaluated(t, func() {
				if _, ok := Constant(e); ok {
					t.Error("taken as a constant")
				}
			})
		})
	}
}

func TestTypeConstraint(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]bool{
		`string`: true, `list(string)`: true, `object({ a = optional(string), b = optional(list(number), [1]) })`: true,
		`map(object({ a = optional(object({ b = optional(bool, true) }), {}) }))`: true,
		`object({ a = optional(string, var.x) })`:                                 false, `nothing`: false,
		`object({ a = optional(set(number), ["1", "1e99"]) })`: true, `object({ a = optional(string, "v1e30000000") })`: true,
		`object({ a = optional(set(number), ["1e30000000"]) })`: false, `object({ a = optional(set(number), ["1e3${"0000000"}"]) })`: false,
		`object({ a = optional(set(number), ["-1E-30000000"]) })`: false, `object({ a = optional(set(number), ["1p90000000"]) })`: false,
		`object({ a = optional(object({ b = set(number) }), { b = ["1e30000000"] }) })`: false,
	} {
		notEvaluated(t, func() {
			if _, ok := TypeConstraint(parseTestExpr(t, src)); ok != want {
				t.Errorf("TypeConstraint(%s) is %v, want %v", src, ok, want)
			}
		})
	}
	for name, src := range evalBombs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := parseTestExpr(t, "map(object({ a = optional(string, "+src+") }))")
			notEvaluated(t, func() {
				if _, ok := TypeConstraint(e); ok {
					t.Error("taken as a constraint")
				}
			})
		})
	}
}

// TestLintBoundedEvaluation runs lint with a base on a module that holds
// each expression where a rule reads a literal.
func TestLintBoundedEvaluation(t *testing.T) {
	t.Parallel()
	tree := func(version, count, value string) map[string]string {
		return map[string]string{"main.tf": "terraform {\n  required_version = " + version + "\n}\nresource \"aws_s3_bucket\" \"b\" {\n  count = " + count +
			"\n}\ndata \"aws_iam_policy_document\" \"d\" {\n  statement {\n    actions   = " + value + "\n    resources = " + value +
			"\n    condition {\n      test     = " + value + "\n      variable = \"aws:x\"\n      values   = [" + value + "]\n    }\n  }\n}\n"}
	}
	base := tree(`">= 1.0"`, "1", `"a"`)
	bombs := maps.Clone(evalBombs)
	maps.Copy(bombs, numberBombs)
	for name, src := range bombs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, h := writeTree(t, base), writeTree(t, tree(src, src, src))
			for _, pair := range [][2]string{{h, b}, {b, h}} {
				notEvaluated(t, func() {
					if _, err := Run(Options{Head: pair[0], Base: pair[1], ProfileDir: testProfile, Limits: DefaultLimits}); err != nil {
						t.Error(err)
					}
				})
			}
		})
	}
}

// TestLongNumberRefused: a file that holds a number over the limit is over a
// parser limit for every reader, on the path that lexes and on the one that
// does not, and text that only looks like one is not.
func TestLongNumberRefused(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]bool{
		"a = 1e300000000\n": true, "a = x[1e300000000]\n": true, "a = 1E+300\n": true, "a = 1e-300\n": true, "a = 1.e300\n": true,
		"a = \"${1e300000000}\"\n": true, "a = 1e99999999999999999999\n": true, "a = 1e-9223372036854775808\n": true,
		"a = 0e9223372036854775807\n": true, "a = 0e-9223372036854775807\n": true, "a = " + strings.Repeat("9", 301) + "e0\n": true,
		"a = " + strings.Repeat("9", 301) + "\n": true, "a = " + strings.Repeat("9", 250) + "e99\n": true, "a = 0." + strings.Repeat("0", 299) + "\n": true,
		"a = 1e299\n": false, "a = 1e-299\n": false, "a = " + strings.Repeat("9", 300) + "\n": false, "a = " + strings.Repeat("9", 201) + "e99\n": false,
		"a = \"12e45678\" # 1e300000000\n": false, "a = \"" + strings.Repeat("9", 400) + "\"\n": false, "a = x1e300\n": false,
	} {
		_, err := ParseBodyOnly("main.tf", []byte(src), DefaultLimits)
		if got := err != nil && IsLimitError(err); got != want {
			t.Errorf("%.40q: %v, want refused %v", src, err, want)
		}
		if _, err := ParsePartial("main.tf", []byte(src), DefaultLimits); (err != nil && IsLimitError(err)) != want {
			t.Errorf("%.40q, partial: %v, want refused %v", src, err, want)
		}
	}
}

// TestAddressMoveOfUnknownInstance: a whole-address move over keys that are
// not known does not place them when another move names one of the instances.
func TestAddressMoveOfUnknownInstance(t *testing.T) {
	t.Parallel()
	res := func(name, keys string) string {
		return "resource \"aws_s3_bucket\" \"" + name + "\" {\n  for_each = " + keys + "\n}\n"
	}
	move := func(from, to string) string { return "moved {\n  from = " + from + "\n  to   = " + to + "\n}\n" }
	const child = "module \"child\" {\n  source = \"./child\"\n}\n"
	const known = `toset(["a"])`
	z := res("z", `toset(["b"])`)
	whole := move("aws_s3_bucket.x", "aws_s3_bucket.y")
	inChild := move("aws_s3_bucket.x", "module.child.aws_s3_bucket.y")
	lostOne := move(`aws_s3_bucket.x["a"]`, `aws_s3_bucket.z["absent"]`)
	for _, c := range []struct {
		name string
		keys []string
		base string // beside the resource x
		head string // KEYS is the repetition of x
		lost bool
	}{
		{"the whole address alone", []string{known, "for", "var"}, "", res("y", "KEYS") + whole, false},
		{"beside one instance", []string{known, "for", "var"}, "", res("y", "KEYS") + z + whole + lostOne, true},
		{"beside another address", []string{known, "for", "var"}, "", res("y", "KEYS") + z + whole +
			move(`aws_s3_bucket.xy["a"]`, `aws_s3_bucket.z["b"]`), false},
		{"into a module alone", []string{known, "for", "var"}, "", child + inChild, false},
		{"into a module, beside one instance", []string{known, "for", "var"}, "", child + z + inChild + lostOne, true},
		{"to one instance, beside one instance", []string{"for", "var"}, "", res("y", known) + z +
			move("aws_s3_bucket.x", `aws_s3_bucket.y["a"]`) + lostOne, true},
		{"the address stays, one instance goes", []string{known, "for", "var"}, "", res("x", "KEYS") + z + lostOne, true},
		{"the address stays, one instance went before", []string{known, "for", "var"}, z + lostOne, res("x", "KEYS") + z + lostOne, false},
		{"the address stays", []string{known, "for", "var"}, "", res("x", "KEYS") + z, false},
	} {
		for _, keys := range c.keys {
			switch keys {
			case "for":
				keys = `{ for k in ["a"] : k => k }`
			case "var":
				keys = "var.keys"
			}
			files := func(src string) map[string]string {
				return map[string]string{"main.tf": strings.ReplaceAll(src, "KEYS", keys), "child/main.tf": res("y", keys)}
			}
			r, err := Run(Options{Head: writeTree(t, files(c.head)), Base: writeTree(t, files(res("x", keys)+c.base)),
				ProfileDir: testProfile, Limits: DefaultLimits})
			if err != nil {
				t.Fatal(err)
			}
			got := slices.ContainsFunc(r.Candidates, func(c Candidate) bool {
				return c.RuleID == "compat.resource-address-changed" && c.File == "main.tf"
			})
			if got != c.lost {
				t.Errorf("%s, keys %s: candidate %v, want %v", c.name, keys, got, c.lost)
			}
		}
	}
}
