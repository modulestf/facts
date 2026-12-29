package behaviour

import (
	"slices"
	"strings"
	"testing"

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
		"two references":               {"  a = var.x\n  b = 1\n", `[local.b, local.a, local.b]`, `[1, var.x, 1]`},
		"a resource reference":         {"  a = aws_x.y.id\n", `[local.a]`, `[aws_x.y.id]`},
		"no local":                     {"", `var.x`, ""},
		"a missing local":              {"", `local.a`, ""},
		"all of local":                 {"  a = 1\n", `local`, ""},
		"an index of local":            {"  a = 1\n", `local["a"]`, ""},
		"a cycle":                      {"  a = local.b\n  b = local.a\n", `local.a`, ""},
		"the longest chain":            {chain(6), `[local.c6]`, `[var.x]`},
		"a chain too long":             {chain(8), `[local.c8]`, ""},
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
