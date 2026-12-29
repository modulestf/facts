package facts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// evalBombs are expressions the evaluator would take minutes or gigabytes
// for.
var evalBombs = map[string]string{
	"nested for directives":  `"` + strings.Repeat("%{for i in [1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1]}", 12) + "x" + strings.Repeat("%{endfor}", 12) + `"`,
	"nested for expressions": strings.Repeat("[for i in [1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1,1] : ", 12) + "1" + strings.Repeat("]", 12),
	"a printed number":       `"a${1e300000000}"`,
	"a printed small number": `"a${1e-300000000}"`,
	"a printed product":      `"a${` + strings.Repeat("1e70000*", 3000) + `1}"`,
	"a remainder":            `1e300000000 % 7`,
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
		`[for i in [1] : i]`: false, `[1][*]`: false, `1 + 1`: true, `true ? 1 : 2`: true, `"%{if true}a%{endif}"`: true, `[1][0]`: true, `{ a = 1 }.a`: true, `-"a"`: false,
		`1e70000`:     true,
		`1e999999999`: false, `-1e999999999`: false, `[1e999999999]`: false,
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
	} {
		if _, ok := TypeConstraint(parseTestExpr(t, src)); ok != want {
			t.Errorf("TypeConstraint(%s) is %v, want %v", src, ok, want)
		}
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
	for name, src := range evalBombs {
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

// TestEvaluationGuarded holds every evaluation of an expression in the
// repository to this package's constant.go.
func TestEvaluationGuarded(t *testing.T) {
	t.Parallel()
	err := filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
			filepath.ToSlash(p) == "../../internal/facts/constant.go" {
			return err
		}
		set := token.NewFileSet()
		f, err := parser.ParseFile(set, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && (s.Sel.Name == "Value" && len(c.Args) == 1 || s.Sel.Name == "TypeConstraintWithDefaults") {
				t.Errorf("%s: %s evaluates an expression outside constant.go", set.Position(c.Pos()), s.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
