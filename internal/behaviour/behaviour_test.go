package behaviour

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modulestf/facts/internal/facts"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const pr556 = "testdata/pr556"

// TestPR556 is the acceptance case: the one-line change that drops
// compact() around vpc_security_group_ids is a wrapper change for L1 and,
// with no schema or with the attribute Optional+Computed, an unknown
// propagation candidate for L1 then L3. The report is the same for a base
// tree and for every diff form and context size.
func TestPR556(t *testing.T) {
	t.Parallel()
	head := filepath.Join(pr556, "head")
	inputs := map[string]Options{
		"base":       {Base: filepath.Join(pr556, "base")},
		"diff -U0":   {Diff: filepath.Join(pr556, "change-u0.diff")},
		"diff -U3":   {Diff: filepath.Join(pr556, "change-u3.diff")},
		"diff -U20":  {Diff: filepath.Join(pr556, "change-u20.diff")},
		"files list": {Diff: filepath.Join(pr556, "files.json")},
	}
	var want []byte
	for _, name := range []string{"base", "diff -U0", "diff -U3", "diff -U20", "files list"} {
		o := inputs[name]
		o.Head, o.Limits = head, facts.DefaultLimits
		r, err := Run(o)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := mustJSON(t, r)
		if want == nil {
			want = got
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: report differs from the base-tree report:\n%s\nwant\n%s", name, got, want)
		}
	}
	golden := filepath.Join(pr556, "expected.json")
	if *update {
		if err := os.WriteFile(golden, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g, want) {
		t.Errorf("report differs from %s (go test -update rewrites it):\n%s", golden, want)
	}
	// The schema example is the golden report, so the schema checks real output.
	example := "../../schema/examples/behaviour.valid.json"
	if *update {
		if err := os.WriteFile(example, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if e, err := os.ReadFile(example); err != nil || !bytes.Equal(e, want) {
		t.Errorf("%s differs from the golden report (go test -update rewrites it)", example)
	}

	r, err := Run(Options{Head: head, Base: filepath.Join(pr556, "base"), Limits: facts.DefaultLimits})
	if err != nil {
		t.Fatal(err)
	}
	// The wrapper change and the unknown propagation candidate share the
	// line and both expressions, so they are one trigger.
	if r.Inert || len(r.Triggers) != 1 || r.Capped != 0 {
		t.Fatalf("want 1 trigger, not inert: %s", mustJSON(t, r))
	}
	w := r.Triggers[0]
	if w.Category != CatWrapper || !slices.Equal(w.AlsoCategories, []string{CatUnknownPropagation}) ||
		!slices.Equal(w.Levels, []string{"L1", "L3"}) || w.Reason == nil || len(w.Cases) != 25 {
		t.Errorf("T-001: %s %v %v reason %s, %d cases; want wrapper-change, also unknown-propagation-candidate, [L1 L3] with a reason and 25 cases",
			w.Category, w.AlsoCategories, w.Levels, str(w.Reason), len(w.Cases))
	}
	for _, tr := range r.Triggers {
		if str(tr.Address) != "aws_rds_cluster.this" || str(tr.Attribute) != "vpc_security_group_ids" ||
			tr.File != "main.tf" || tr.Line == nil || *tr.Line != 10 || !tr.Pure {
			t.Errorf("%s: %s %s %s:%v pure %v", tr.ID, str(tr.Address), str(tr.Attribute), tr.File, tr.Line, tr.Pure)
		}
		if str(tr.BaseExpr) != "compact(concat(aws_security_group.this[*].id, var.vpc_security_group_ids))" ||
			str(tr.HeadExpr) != "concat(aws_security_group.this[*].id, var.vpc_security_group_ids)" {
			t.Errorf("%s: base %s head %s", tr.ID, str(tr.BaseExpr), str(tr.HeadExpr))
		}
		if len(tr.ReferencedInputs) != 1 || tr.ReferencedInputs[0].Name != "vpc_security_group_ids" || tr.ReferencedInputs[0].Type != "list(string)" ||
			tr.ReferencedInputs[0].Declaration == nil || tr.ReferencedInputs[0].Declaration.Added {
			t.Errorf("%s: inputs %v", tr.ID, tr.ReferencedInputs)
		}
		if !slices.Equal(tr.ContextualRefs, []string{"aws_security_group.this"}) {
			t.Errorf("%s: contextual refs %v", tr.ID, tr.ContextualRefs)
		}
	}
	if len(r.Entries) != 1 || r.Entries[0].Path != "main.tf" || r.Entries[0].ChangeKind != KindModified ||
		r.Entries[0].Inert || !slices.Equal(r.Entries[0].TriggerIDs, []string{"T-001"}) {
		t.Errorf("entries: %s", mustJSON(t, r.Entries))
	}
}

// TestPR556Schema: Optional+Computed in the schema keeps the unknown
// propagation trigger; Optional only drops it.
func TestPR556Schema(t *testing.T) {
	for file, want := range map[string][]string{
		"schema-optional-computed.json": {CatWrapper, CatUnknownPropagation},
		"schema-optional.json":          {CatWrapper},
	} {
		r, err := Run(Options{Head: filepath.Join(pr556, "head"), Base: filepath.Join(pr556, "base"),
			Schema: filepath.Join(pr556, file), Limits: facts.DefaultLimits})
		if err != nil {
			t.Fatal(err)
		}
		if got := categories(r); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", file, got, want)
		}
		d := r.Triggers[0].ContextualRefDetails
		if len(d) != 1 || d[0].Text != "aws_security_group.this[*].id" || d[0].Kind != "resource" ||
			str(d[0].Type) != "string" || str(d[0].Multi) != "count" {
			t.Errorf("%s: contextual ref details %s", file, mustJSON(t, d))
		}
	}
}

// TestSchemaFailsClosed: a schema without the provider, the type or the
// attribute keeps the unknown propagation trigger.
func TestSchemaFailsClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, doc string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	docs := map[string]string{
		"no-provider.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/random":{}}}`,
		"no-type.json":     `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/aws":{"resource_schemas":{}}}}`,
		"no-attr.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/aws":{"resource_schemas":` +
			`{"aws_rds_cluster":{"version":0,"block":{"attributes":{}}}}}}}`,
	}
	for name, doc := range docs {
		r, err := Run(Options{Head: filepath.Join(pr556, "head"), Base: filepath.Join(pr556, "base"),
			Schema: write(name, doc), Limits: facts.DefaultLimits})
		if err != nil {
			t.Fatal(err)
		}
		if got := categories(r); !slices.Equal(got, []string{CatWrapper, CatUnknownPropagation}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	if _, err := Run(Options{Head: filepath.Join(pr556, "head"), Base: filepath.Join(pr556, "base"),
		Schema: write("bad.json", "{"), Limits: facts.DefaultLimits}); err == nil {
		t.Error("a malformed schema file must be an error")
	}
}

const rds = `resource "aws_rds_cluster" "this" {
  engine = "aurora"
}
`

// iamPath returns a tree whose example sets the IAM path "/" on a role, a
// policy and a roles data source and reads other attributes of them, with
// readme as the text of every README.
func iamPath(main, readme string) map[string]string {
	return map[string]string{
		"main.tf": main,
		"examples/postgres/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\n" +
			"resource \"aws_iam_policy\" \"p\" {\n  path = \"/\"\n}\n" +
			"data \"aws_iam_roles\" \"all\" {\n  path_prefix = \"/\"\n}\n" +
			"resource \"aws_iam_role_policy_attachment\" \"a\" {\n  role       = aws_iam_role.r.name\n  policy_arn = aws_iam_policy.p.arn\n}\n" +
			"output \"arns\" {\n  value = data.aws_iam_roles.all.arns\n}\n",
		"README.md":                   readme,
		"examples/postgres/README.md": readme,
		"examples/mysql/README.md":    readme,
		"examples/mysql/main.tf":      "module \"db\" {\n  source = \"../../\"\n}\n",
	}
}

// sepRead returns a tree where "/" reaches code that may join it to
// path.module: the only read site is the "/" itself.
func sepRead(files map[string]string, readme string) map[string]string {
	out := map[string]string{"README.md": readme, "modules/sub/README.md": readme}
	maps.Copy(out, files)
	return out
}

// fooRead is sepRead with a README in modules/foo as well.
func fooRead(files map[string]string, readme string) map[string]string {
	out := sepRead(files, readme)
	out["modules/foo/README.md"] = readme
	return out
}

var (
	sepVars    = "variable \"sep\" {\n  type    = string\n  default = \"/\"\n}\nvariable \"doc\" {\n  type = string\n}\n"
	sepDefault = map[string]string{"main.tf": sepVars + "locals {\n  dir = path.module\n}\n" +
		"resource \"aws_s3_object\" \"o\" {\n  source = \"${local.dir}${var.sep}${var.doc}\"\n}\n"}
	sepJoin = map[string]string{"main.tf": sepVars +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(var.sep, [path.module, var.doc])\n}\n"}
	sepFormat = map[string]string{"main.tf": sepVars +
		"resource \"aws_s3_object\" \"o\" {\n  source = format(\"%s%s%s\", path.module, var.sep, var.doc)\n}\n"}
	sepModule = map[string]string{
		"modules/sub/main.tf": "variable \"sep\" {\n  type = string\n}\nvariable \"doc\" {\n  type = string\n}\n" +
			"resource \"aws_s3_object\" \"o\" {\n  source = join(var.sep, [path.module, var.doc])\n}\n",
		"examples/a/main.tf": "module \"sub\" {\n  source = \"../../modules/sub\"\n  sep    = \"/\"\n  doc    = var.doc\n}\n",
	}
	sepChild = map[string]string{
		"main.tf": "module \"child\" {\n  source = \"./modules/sub\"\n  base   = path.module\n}\n",
		"modules/sub/main.tf": "variable \"base\" {\n  type    = string\n  default = \"/\"\n}\n" +
			"resource \"aws_s3_object\" \"o\" {\n  source = \"${var.base}/README.md\"\n}\n",
	}
	notIAMModule = map[string]string{"main.tf": "module \"aws_iam_policy\" {\n  source = \"./modules/sub\"\n  path   = \"/\"\n}\n"}
	notIAMType   = map[string]string{"main.tf": "resource \"aws_demo_widget\" \"w\" {\n  path = \"/\"\n}\n"}
	notIAMPath   = map[string]string{"main.tf": "resource \"aws_iam_role\" \"r\" {\n  name = \"/\"\n}\n"}
	iamRole      = "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\n"
	// the "/" of each tree below is the only literal that reaches modules/sub/README.md
	iamPathJoined = map[string]string{"modules/sub/main.tf": iamRole +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, aws_iam_role.r.path, \"README.md\"])\n}\n"}
	iamWholeJoined = map[string]string{"modules/sub/main.tf": iamRole + "locals {\n  role = aws_iam_role.r\n}\n" +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, local.role.path, \"README.md\"])\n}\n"}
	iamCounted = "resource \"aws_iam_role\" \"r\" {\n  count = 1\n  path  = \"/\"\n}\n"
	iamIndexed = map[string]string{"modules/sub/main.tf": iamCounted +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, aws_iam_role.r[0].path, \"README.md\"])\n}\n"}
	iamSplat = map[string]string{"modules/sub/main.tf": iamCounted +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, one(aws_iam_role.r[*].path), \"README.md\"])\n}\n"}
	iamDataRead = map[string]string{"modules/sub/main.tf": "data \"aws_iam_roles\" \"all\" {\n  path_prefix = \"/\"\n}\n" +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, data.aws_iam_roles.all.path_prefix, \"README.md\"])\n}\n"}
	ssmPath    = map[string]string{"main.tf": "resource \"aws_ssm_parameter\" \"p\" {\n  path = \"/\"\n}\n"}
	iamDocPath = map[string]string{"main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"README.md\"\n}\n"}
	iamPolicy  = "resource \"aws_iam_policy\" \"p\" {\n  path = \"/\"\n}\n"
	iamFormat  = map[string]string{"modules/foo/main.tf": iamPolicy +
		"resource \"aws_s3_object\" \"o\" {\n  source = format(\"%s%s%s\", path.module, aws_iam_policy.p.path, \"README.md\")\n}\n"}
	iamSep = map[string]string{"modules/foo/main.tf": iamPolicy +
		"resource \"aws_s3_object\" \"o\" {\n  source = join(aws_iam_policy.p.path, [path.module, \"README.md\"])\n}\n"}
	iamModule = map[string]string{"examples/a/main.tf": "module \"policy\" {\n  source = \"terraform-aws-modules/iam/aws//modules/iam-policy\"\n  path   = \"/\"\n}\n"}
	// the "/" of iamLocalModule goes only to the IAM path of a role the tree holds
	iamLocalModule = map[string]string{
		"examples/a/main.tf": "locals {\n  name = replace(var.name, \"/\", \"-\")\n}\n" +
			"module \"vpc\" {\n  source        = \"../../\"\n  iam_role_path = \"/\"\n}\n",
		"main.tf": "variable \"iam_role_path\" {\n  type    = string\n  default = null\n}\n" +
			"resource \"aws_iam_role\" \"r\" {\n  path = var.iam_role_path\n}\n",
	}
)

func TestInert(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		base, head map[string]string
		inert      bool
		cats       []string
	}{
		{"readme only", map[string]string{"main.tf": rds, "README.md": "a\n"},
			map[string]string{"main.tf": rds, "README.md": "b\n"}, true, nil},
		{"docs dir and github", map[string]string{"main.tf": rds, "docs/x.png": "a", ".github/workflows/ci.yml": "a"},
			map[string]string{"main.tf": rds, "docs/x.png": "b", ".github/workflows/ci.yml": "b"}, true, nil},
		{"comment only in tf", map[string]string{"main.tf": rds},
			map[string]string{"main.tf": "# a comment\n" + rds}, true, nil},
		{"block moved between files", map[string]string{"main.tf": rds, "other.tf": ""},
			map[string]string{"main.tf": "", "other.tf": rds}, true, nil},
		{"readme read by file()", map[string]string{"main.tf": rds + `output "r" { value = file("${path.module}/README.md") }` + "\n", "README.md": "a\n"},
			map[string]string{"main.tf": rds + `output "r" { value = file("${path.module}/README.md") }` + "\n", "README.md": "b\n"}, false, []string{CatNonHCL}},
		{"readme read through a cwd relative path", map[string]string{"main.tf": rds, "examples/a/main.tf": `locals { x = file("../../README.md") }` + "\n", "README.md": "a\n"},
			map[string]string{"main.tf": rds, "examples/a/main.tf": `locals { x = file("../../README.md") }` + "\n", "README.md": "b\n"}, false, []string{CatNonHCL}},
		{"docs read by fileset prefix", map[string]string{"main.tf": `locals { x = fileset("${path.module}/docs", "*.md") }` + "\n", "docs/a.md": "a"},
			map[string]string{"main.tf": `locals { x = fileset("${path.module}/docs", "*.md") }` + "\n", "docs/a.md": "b"}, false, []string{CatNonHCL}},
		{"other path read is still inert", map[string]string{"main.tf": `locals { x = file("${path.module}/policy.json") }` + "\n", "README.md": "a"},
			map[string]string{"main.tf": `locals { x = file("${path.module}/policy.json") }` + "\n", "README.md": "b"}, true, nil},
		{"dynamic read site", map[string]string{"main.tf": `locals { x = file(var.path) }` + "\n", "README.md": "a"},
			map[string]string{"main.tf": `locals { x = file(var.path) }` + "\n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"templatefile with a dynamic suffix", map[string]string{"main.tf": `locals { x = templatefile("${path.module}/${var.t}", {}) }` + "\n", "README.md": "a"},
			map[string]string{"main.tf": `locals { x = templatefile("${path.module}/${var.t}", {}) }` + "\n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"local-exec command", map[string]string{"main.tf": "resource \"terraform_data\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"cat README.md\"\n  }\n}\n", "README.md": "a"},
			map[string]string{"main.tf": "resource \"terraform_data\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"cat README.md\"\n  }\n}\n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"archive source_dir", map[string]string{"main.tf": `data "archive_file" "z" { source_dir = "${path.module}/docs" }` + "\n", "docs/a.md": "a"},
			map[string]string{"main.tf": `data "archive_file" "z" { source_dir = "${path.module}/docs" }` + "\n", "docs/a.md": "b"}, false, []string{CatNonHCL}},
		{"parse failure elsewhere", map[string]string{"main.tf": rds, "broken.tf": "x = \n", "README.md": "a"},
			map[string]string{"main.tf": rds, "broken.tf": "x = \n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"json configuration elsewhere", map[string]string{"main.tf": rds, "x.tf.json": "{}", "README.md": "a"},
			map[string]string{"main.tf": rds, "x.tf.json": "{}", "README.md": "b"}, false, []string{CatNonHCL}},
		{"opentofu configuration elsewhere", map[string]string{"main.tf": rds, "x.tofu": "locals {\n  r = file(\"${path.module}/README.md\")\n}\n", "README.md": "a"},
			map[string]string{"main.tf": rds, "x.tofu": "locals {\n  r = file(\"${path.module}/README.md\")\n}\n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"opentofu json configuration elsewhere", map[string]string{"main.tf": rds, "x.tofu.json": "{}", "README.md": "a"},
			map[string]string{"main.tf": rds, "x.tofu.json": "{}", "README.md": "b"}, false, []string{CatNonHCL}},
		{"opentofu file changed", map[string]string{"main.tf": rds, "x.tofu": "locals {}\n"},
			map[string]string{"main.tf": rds, "x.tofu": "# c\nlocals {}\n"}, false, []string{CatUnclassified}},
		{"opentofu json file changed", map[string]string{"main.tf": rds, "x.tofu.json": "{}"},
			map[string]string{"main.tf": rds, "x.tofu.json": "{ }"}, false, []string{CatUnclassified}},
		{"lock file", map[string]string{"main.tf": rds, ".terraform.lock.hcl": "a"},
			map[string]string{"main.tf": rds, ".terraform.lock.hcl": "b"}, false, []string{CatNonHCL}},
		{"script", map[string]string{"main.tf": rds, "scripts/x.sh": "a"},
			map[string]string{"main.tf": rds, "scripts/x.sh": "b"}, false, []string{CatNonHCL}},
		{"iam path of / reads no file", iamPath(rds, "a"), iamPath(rds, "b"), true, nil},
		{"iam path of / beside a file read", iamPath(rds+`output "r" { value = file("${path.module}/README.md") }`+"\n", "a"),
			iamPath(rds+`output "r" { value = file("${path.module}/README.md") }`+"\n", "b"), false, []string{CatNonHCL}},
		{"slash in a variable default joined in a template",
			sepRead(sepDefault, "a"), sepRead(sepDefault, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash in a variable default as a join separator",
			sepRead(sepJoin, "a"), sepRead(sepJoin, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash in a variable default in a format call",
			sepRead(sepFormat, "a"), sepRead(sepFormat, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash passed to a submodule as a module argument",
			sepRead(sepModule, "a"), sepRead(sepModule, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash as a child variable default beside path.module passed in",
			sepRead(sepChild, "a"), sepRead(sepChild, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash path of a module named like an iam type", sepRead(notIAMModule, "a"), sepRead(notIAMModule, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash path of a resource that is not iam", sepRead(notIAMType, "a"), sepRead(notIAMType, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash name of an iam resource", sepRead(notIAMPath, "a"), sepRead(notIAMPath, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam path read by path and joined", sepRead(iamPathJoined, "a"), sepRead(iamPathJoined, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam role read whole and joined", sepRead(iamWholeJoined, "a"), sepRead(iamWholeJoined, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam role read by index", sepRead(iamIndexed, "a"), sepRead(iamIndexed, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam role read by splat", sepRead(iamSplat, "a"), sepRead(iamSplat, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam data source read by path_prefix", sepRead(iamDataRead, "a"), sepRead(iamDataRead, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"slash path of an ssm parameter", sepRead(ssmPath, "a"), sepRead(ssmPath, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam path that is not / alone", sepRead(iamDocPath, "a"), sepRead(iamDocPath, "b"), false, []string{CatNonHCL}},
		{"iam policy path in a format call", fooRead(iamFormat, "a"), fooRead(iamFormat, "b"), false, []string{CatNonHCL, CatNonHCL, CatNonHCL}},
		{"iam policy path as a join separator", fooRead(iamSep, "a"), fooRead(iamSep, "b"), false, []string{CatNonHCL, CatNonHCL, CatNonHCL}},
		{"iam path module argument is still a read site",
			sepRead(iamModule, "a"), sepRead(iamModule, "b"), false, []string{CatNonHCL, CatNonHCL}},
		{"iam path module argument to a module the tree holds reads no file",
			sepRead(iamLocalModule, "a"), sepRead(iamLocalModule, "b"), true, nil},
		{"iam path with a dynamic part is still a read site", map[string]string{"main.tf": rds + "resource \"aws_iam_role\" \"t\" {\n  path = \"/${var.team}/\"\n}\n", "README.md": "a"},
			map[string]string{"main.tf": rds + "resource \"aws_iam_role\" \"t\" {\n  path = \"/${var.team}/\"\n}\n", "README.md": "b"}, false, []string{CatNonHCL}},
		{"no change", map[string]string{"main.tf": rds}, map[string]string{"main.tf": rds}, true, nil},
		{"comment in a tf file a read site hashes", map[string]string{"main.tf": rds + `locals { h = filemd5("${path.module}/main.tf") }` + "\n"},
			map[string]string{"main.tf": "# c\n" + rds + `locals { h = filemd5("${path.module}/main.tf") }` + "\n"}, false, []string{CatNonHCL}},
		{"comment in a tf file with an incomplete scan", map[string]string{"main.tf": rds, "x.tf.json": "{}"},
			map[string]string{"main.tf": "# c\n" + rds, "x.tf.json": "{}"}, false, []string{CatNonHCL}},
		{"heredoc line break", map[string]string{"main.tf": "locals {\n  s = <<EOT\na\nb\nEOT\n}\n"},
			map[string]string{"main.tf": "locals {\n  s = <<EOT\na b\nEOT\n}\n"}, false, []string{CatLiteral}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runPair(t, c.base, c.head, "")
			if r.Inert != c.inert || !slices.Equal(categories(r), c.cats) {
				t.Errorf("inert %v %v, want %v %v:\n%s", r.Inert, categories(r), c.inert, c.cats, mustJSON(t, r))
			}
			for _, e := range r.Entries {
				if e.Inert && len(e.TriggerIDs) > 0 {
					t.Errorf("%s: inert entry with triggers", e.Path)
				}
				if !e.Inert && len(e.TriggerIDs) == 0 {
					t.Errorf("%s: non-inert entry with no trigger", e.Path)
				}
			}
		})
	}
}

func TestModeOnlyChange(t *testing.T) {
	files := map[string]string{"main.tf": rds, "README.md": "a\n"}
	base, head := writeTree(t, files), writeTree(t, files)
	if err := os.Chmod(filepath.Join(head, "README.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := Run(Options{Head: head, Base: base, Limits: facts.DefaultLimits})
	if err != nil {
		t.Fatal(err)
	}
	if r.Inert || len(r.Entries) != 1 || r.Entries[0].ChangeKind != KindMode || len(r.Triggers) != 1 ||
		r.Triggers[0].ChangeKind != KindMode || r.Triggers[0].Category != CatUnclassified {
		t.Errorf("mode-only change: %s", mustJSON(t, r))
	}
}

func TestRename(t *testing.T) {
	r := runPair(t, map[string]string{"main.tf": rds, "a.txt": "same"}, map[string]string{"main.tf": rds, "b.txt": "same"}, "")
	if len(r.Entries) != 1 || r.Entries[0].ChangeKind != KindRenamed || r.Entries[0].Path != "b.txt" ||
		str(r.Entries[0].PreviousPath) != "a.txt" {
		t.Errorf("rename: %s", mustJSON(t, r.Entries))
	}
}

// TestCategories checks one change per category.
func TestCategories(t *testing.T) {
	t.Parallel()
	vars := "variable \"a\" {\n  type    = string\n  default = \"x\"\n}\nvariable \"n\" {\n  type = number\n  default = 1\n}\n"
	cases := []struct {
		name        string
		base, head  string
		cat         string
		levels      []string
		address     string
		attribute   string
		emptyReason bool
	}{
		{"wrapper added", `locals { x = var.a }`, `locals { x = trimspace(var.a) }`, CatWrapper, []string{"L1"}, "local.x", "", true},
		{"wrapper swapped", `locals { x = upper(var.a) }`, `locals { x = lower(var.a) }`, CatWrapper, []string{"L1"}, "local.x", "", true},
		{"local changed", `locals { x = var.a }`, `locals { x = "${var.a}-y" }`, CatLocalsOutputs, []string{"L1"}, "local.x", "", true},
		{"local added", ``, `locals { x = var.a }`, CatLocalsOutputs, []string{"L1"}, "local.x", "", true},
		{"output changed", `output "o" { value = var.a }`, `output "o" { value = var.n }`, CatLocalsOutputs, []string{"L1"}, "output.o", "value", true},
		{"conditional", `locals { x = var.n > 1 ? "a" : "b" }`, `locals { x = var.n > 2 ? "a" : "b" }`, CatCountForEach, []string{"L1"}, "local.x", "", true},
		{"count", "resource \"aws_s3_bucket\" \"b\" {\n  count = var.n\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  count = var.n + 1\n}\n", CatCountForEach, []string{"L1", "L2"}, "aws_s3_bucket.b", "count", true},
		{"default", "variable \"d\" {\n  default = 1\n}\n", "variable \"d\" {\n  default = 2\n}\n", CatDefault, []string{"L1"}, "var.d", "default", true},
		{"type", "variable \"d\" {\n  type = string\n}\n", "variable \"d\" {\n  type = number\n}\n", CatTypeValidation, []string{"L1"}, "var.d", "type", true},
		{"validation", "variable \"d\" {\n  type = string\n}\n", "variable \"d\" {\n  type = string\n  validation {\n    condition     = length(var.d) > 0\n    error_message = \"x\"\n  }\n}\n", CatTypeValidation, []string{"L1"}, "var.d", "validation", true},
		{"literal", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"a\"\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"b\"\n}\n", CatLiteral, []string{"L4"}, "aws_s3_bucket.b", "bucket", true},
		{"resource added", ``, "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"b\"\n}\n", CatResourceAddRemove, []string{"L4"}, "aws_s3_bucket.b", "", true},
		{"module removed", "module \"m\" {\n  source = \"./m\"\n}\n", ``, CatResourceAddRemove, []string{"L4"}, "module.m", "", true},
		{"lifecycle", "resource \"aws_s3_bucket\" \"b\" {\n  lifecycle {\n    prevent_destroy = false\n  }\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  lifecycle {\n    prevent_destroy = true\n  }\n}\n", CatLifecycle, []string{"L4"}, "aws_s3_bucket.b", "lifecycle.prevent_destroy", true},
		{"dynamic", "resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"x\" {\n    for_each = var.a\n    content {}\n  }\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"x\" {\n    for_each = var.n\n    content {}\n  }\n}\n", CatDynamic, []string{"L1"}, "aws_s3_bucket.b", "dynamic.x", true},
		{"moved", ``, "moved {\n  from = aws_s3_bucket.a\n  to   = aws_s3_bucket.b\n}\n", CatMoved, []string{}, "aws_s3_bucket.b", "", false},
		{"renamed resource", "resource \"aws_s3_bucket\" \"a\" {\n  bucket = \"x\"\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"x\"\n}\n", CatMoved, []string{}, "aws_s3_bucket.b", "", false},
		{"version floor", "terraform {\n  required_version = \">= 1.0\"\n}\n", "terraform {\n  required_version = \">= 1.5\"\n}\n", CatVersionFloor, []string{"compat"}, "terraform", "required_version", true},
		{"provider floor", "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \">= 5.0\"\n    }\n  }\n}\n", "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \">= 6.0\"\n    }\n  }\n}\n", CatVersionFloor, []string{"compat"}, "terraform", "required_providers.aws", true},
		{"provisioner", "resource \"terraform_data\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"echo a\"\n  }\n}\n", "resource \"terraform_data\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"echo b\"\n  }\n}\n", CatUnclassified, []string{}, "terraform_data.x", "provisioner.local-exec", false},
		// Merged with the unknown propagation candidate of the same
		// expressions, which brings L1, L3 and its reason.
		{"general expression", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = var.a\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = local.x\n}\n", CatUnclassified, []string{"L1", "L3", "L4"}, "aws_s3_bucket.b", "bucket", false},
		{"provider block", "provider \"aws\" {\n  region = \"a\"\n}\n", "provider \"aws\" {\n  region = \"b\"\n}\n", CatLiteral, []string{"L4"}, "provider.aws", "region", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runPair(t, map[string]string{"variables.tf": vars, "main.tf": c.base + "\n"},
				map[string]string{"variables.tf": vars, "main.tf": c.head + "\n"}, "")
			// A resource attribute with no schema also yields an unknown
			// propagation trigger; this test looks at the first one only.
			if len(r.Triggers) == 0 {
				t.Fatalf("no trigger: %s", mustJSON(t, r))
			}
			tr := r.Triggers[0]
			if tr.Category != c.cat || !slices.Equal(tr.Levels, c.levels) || str(tr.Address) != c.address ||
				(c.attribute != "" && str(tr.Attribute) != c.attribute) || (tr.Reason == nil) != c.emptyReason {
				t.Errorf("got %s %v %s %s reason %s, want %s %v %s %s:\n%s", tr.Category, tr.Levels, str(tr.Address),
					str(tr.Attribute), str(tr.Reason), c.cat, c.levels, c.address, c.attribute, mustJSON(t, r))
			}
		})
	}
}

// TestDescriptionMustBeConstant: a description change is inert only when the
// head's value is a constant Terraform reads as a string. Any other
// expression stops the module from loading.
func TestDescriptionMustBeConstant(t *testing.T) {
	blocks := []struct{ name, open, cat string }{
		{"variable", "variable \"d\" {\n  type = string\n", CatTypeValidation},
		{"output", "output \"d\" {\n  value = 1\n", CatLocalsOutputs},
	}
	cases := []struct {
		name, base, head string
		inert            bool
	}{
		{"string", `"a"`, `"b"`, true},
		{"added", "", `"b"`, true},
		{"removed", `"a"`, "", true},
		{"heredoc", `"a"`, "<<-EOT\n    b\n  EOT", true},
		{"escaped template", `"a"`, `"$${var.x}"`, true},
		{"number", `"a"`, `5`, true},
		{"reference made constant", `"${var.x}"`, `"b"`, false},
		{"reference removed", `var.x`, "", false},
		{"variable", `"a"`, `var.x`, false},
		{"interpolation", `"a"`, `"b ${var.x}"`, false},
		{"bare word", `"a"`, `b`, false},
		{"function", `"a"`, `upper("b")`, false},
		{"for directive", `"a"`, `"%{for i in [1]}b%{endfor}"`, false},
		{"null", `"a"`, `null`, false},
		{"list", `"a"`, `["b"]`, false},
	}
	for _, b := range blocks {
		for _, c := range cases {
			t.Run(b.name+"/"+c.name, func(t *testing.T) {
				src := func(v string) map[string]string {
					if v != "" {
						v = "  description = " + v + "\n"
					}
					return map[string]string{"main.tf": b.open + v + "}\n"}
				}
				r := runPair(t, src(c.base), src(c.head), "")
				if r.Inert != c.inert {
					t.Fatalf("inert %v, want %v: %s", r.Inert, c.inert, mustJSON(t, r))
				}
				if c.inert {
					return
				}
				if len(r.Triggers) != 1 || r.Triggers[0].Category != b.cat || str(r.Triggers[0].Attribute) != "description" ||
					len(r.Triggers[0].Levels) != 0 || str(r.Triggers[0].Reason) != reasonDescription {
					t.Fatalf("want one %s trigger at description with no level: %s", b.cat, mustJSON(t, r))
				}
				if ts := evalTrigger(r.Triggers[0], &Ladder{}, nil, nil, nil, false); ts.State != StateUnverifiable {
					t.Errorf("claims-eval: %s (%s), want unverifiable", ts.State, ts.Reason)
				}
			})
		}
	}
}

// TestDescriptionNotEvaluated: a nested for directive takes time exponential
// in its depth to evaluate, so a description is judged before any evaluation.
func TestDescriptionNotEvaluated(t *testing.T) {
	list := "[" + strings.Repeat("1,", 20) + "1]"
	text := "x"
	for range 12 {
		text = "%{for i in " + list + "}" + text + "%{endfor}"
	}
	src := func(d string) map[string]string {
		return map[string]string{"main.tf": "variable \"d\" {\n  description = \"" + d + "\"\n}\n"}
	}
	done := make(chan *Report, 1)
	base, head := src("a"), src(text)
	go func() { done <- runPair(t, base, head, "") }()
	select {
	case r := <-done:
		if len(r.Triggers) != 1 {
			t.Errorf("want one trigger: %s", mustJSON(t, r))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the description was evaluated")
	}
}

// TestNewBlockWithRefusedDescription: a new variable or output whose
// description Terraform refuses has no level and follows no other trigger.
func TestNewBlockWithRefusedDescription(t *testing.T) {
	const res = "resource \"aws_s3_bucket\" \"b\" {\n  bucket = "
	for name, c := range map[string]struct{ base, head string }{
		"variable": {res + "\"a\"\n}\n", res + "var.n\n}\nvariable \"n\" {\n  description = var.x\n  default     = null\n}\n"},
		"output":   {res + "\"a\"\n}\n", res + "\"a\"\n}\noutput \"n\" {\n  description = var.x\n  value       = 1\n}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runPair(t, map[string]string{"main.tf": c.base}, map[string]string{"main.tf": c.head}, "")
			for _, tr := range r.Triggers {
				if a := str(tr.Address); a == "var.n" || a == "output.n" {
					if len(tr.Levels) != 0 || tr.Follows != nil || str(tr.Reason) != reasonDescription {
						t.Errorf("want no level and no follows: %s", mustJSON(t, r))
					}
					return
				}
			}
			t.Errorf("no trigger for the new block: %s", mustJSON(t, r))
		})
	}
}

// TestRefusedShapes: a shape Terraform refuses, or an empty block, that the
// comparison by argument would drop is a trigger, whichever revision holds it.
func TestRefusedShapes(t *testing.T) {
	const good = "variable \"d\" {\n  type = string\n}\noutput \"o\" {\n  value = 1\n}\nlocals {\n  a = 1\n}\nterraform {\n  required_providers {\n    aws = {\n      source = \"hashicorp/aws\"\n    }\n    random = {\n      source = \"hashicorp/random\"\n    }\n  }\n}\n" +
		"resource \"aws_s3_bucket\" \"b\" {\n  x {\n    y = 1\n  }\n  lifecycle {\n    prevent_destroy = true\n  }\n}\n"
	for name, edit := range map[string][2]string{
		"a root argument":                   {"locals {\n", "description = \"x\"\nlocals {\n"},
		"a label on locals":                 {"locals {", "locals \"x\" {"},
		"a block in locals":                 {"  a = 1\n", "  a = 1\n  b {}\n"},
		"a label on terraform":              {"terraform {", "terraform \"x\" {"},
		"a label on required_providers":     {"required_providers {", "required_providers \"x\" {"},
		"a second required_providers block": {"    random = {", "  }\n  required_providers {\n    random = {"},
		"a label on a nested block":         {"  x {", "  x \"l\" {"},
		"a label on lifecycle":              {"lifecycle {", "lifecycle \"l\" {"},
		"an empty lifecycle in a variable":  {"  type = string\n", "  type = string\n  lifecycle {}\n"},
		"a lifecycle in a variable":         {"  type = string\n", "  type = string\n  lifecycle {\n    ignore_changes = []\n  }\n"},
		"an unknown block in a variable":    {"  type = string\n", "  type = string\n  x {}\n"},
		"an empty lifecycle in an output":   {"  value = 1\n", "  value = 1\n  lifecycle {}\n"},
		"an empty labelled lifecycle":       {"  x {\n", "  lifecycle \"l\" {}\n  x {\n"},
		"an empty block in lifecycle":       {"    prevent_destroy = true\n", "    prevent_destroy = true\n    x {}\n"},
		"an empty nested block":             {"    y = 1\n", "    y = 1\n    z {}\n"},
		"a second lifecycle block":          {"  lifecycle {", "  lifecycle {\n    prevent_destroy = true\n  }\n  lifecycle {"},
	} {
		bad := strings.Replace(good, edit[0], edit[1], 1)
		if bad == good {
			t.Fatalf("%s: the edit changed nothing", name)
		}
		for dir, pair := range map[string][2]string{"added": {good, bad}, "removed": {bad, good}} {
			t.Run(name+"/"+dir, func(t *testing.T) {
				if r := runPair(t, map[string]string{"main.tf": pair[0]}, map[string]string{"main.tf": pair[1]}, ""); r.Inert || len(r.Triggers) == 0 {
					t.Errorf("want a trigger: %s", mustJSON(t, r))
				}
			})
		}
	}
}

// TestIndirectReads: a description edit is not inert when something may read
// the file through a link or a dynamic path that climbs out of its static
// text, and stays inert when no such path can end at the file.
func TestIndirectReads(t *testing.T) {
	const v = "variable \"p\" {\n  type = string\n}\n"
	out := func(e string) string { return v + "output \"o\" {\n  value = " + e + "\n}\n" }
	for name, c := range map[string]struct {
		extra map[string]string // "->" marks a link
		inert bool
	}{
		"a link to the file":              {map[string]string{"o.tf": out(`file("${path.module}/alias.txt")`), "alias.txt": "->variables.tf"}, false},
		"through a linked directory":      {map[string]string{"o.tf": out(`file("${path.module}/up/variables.tf")`), "docs/x.txt": "", "up": "->."}, false},
		"a link nothing reads":            {map[string]string{"o.tf": out(`file("${path.module}/x.txt")`), "x.txt": "", "alias.txt": "->variables.tf"}, true},
		"a suffix that climbs":            {map[string]string{"o.tf": out(`file("${path.module}/docs/${var.p}")`), "docs/x.txt": ""}, false},
		"a name part that climbs":         {map[string]string{"o.tf": out(`file("${path.module}/docs/a-${var.p}.tf")`), "docs/x.txt": ""}, false},
		"a string a provider may read":    {map[string]string{"o.tf": out(`"docs/${var.p}"`), "docs/x.txt": ""}, false},
		"a tail of another extension":     {map[string]string{"o.tf": out(`file("${path.module}/docs/${var.p}.json")`), "docs/x.json": ""}, true},
		"an ARN":                          {map[string]string{"o.tf": out(`"arn:aws:iam::aws:policy/${var.p}"`), "docs/x.txt": ""}, true},
		"a name with a prefix":            {map[string]string{"o.tf": out(`"queue-${var.p}"`), "docs/x.txt": ""}, true},
		"a namespaced function":           {map[string]string{"o.tf": out(`core::file(var.p)`)}, false},
		"a namespaced template":           {map[string]string{"o.tf": out(`core::templatefile("${path.module}/t.tpl", {})`), "t.tpl": `${core::file("variables.tf")}`}, false},
		"a call in a template":            {map[string]string{"o.tf": out(`templatefile("${path.module}/t.tpl", {})`), "t.tpl": `${core::file("variables.tf")}`}, false},
		"a provider's function":           {map[string]string{"o.tf": out(`provider::x::read("a")`)}, false},
		"a template string":               {map[string]string{"o.tf": out(`templatestring(var.p, {})`)}, false},
		"another namespaced function":     {map[string]string{"o.tf": out(`core::upper(var.p)`)}, true},
		"a template in a template":        {map[string]string{"o.tf": out(`file("${"docs/${var.p}"}")`), "docs/x.txt": ""}, false},
		"a path in parentheses":           {map[string]string{"o.tf": out(`file(("docs/${var.p}"))`), "docs/x.txt": ""}, false},
		"the file in another letter case": {map[string]string{"o.tf": out(`file("${path.module}/VARIABLES.tf")`)}, false},
		"a link in another letter case":   {map[string]string{"o.tf": out(`file("ALIAS.txt")`), "alias.txt": "->variables.tf"}, false},
		"a backslash path":                {map[string]string{"o.tf": out(`file("docs\\..\\variables.tf")`)}, false},
		"a dynamic fileset pattern":       {map[string]string{"o.tf": out(`fileset("${path.module}/docs", var.p)`), "docs/x.txt": ""}, false},
		"a literal fileset":               {map[string]string{"o.tf": out(`fileset("${path.module}/docs", "*.txt")`), "docs/x.txt": ""}, true},
		"a climbing template beside docs": {map[string]string{"o.tf": out(`templatefile("${path.module}/t/${var.p}.tpl", {})`), "t/x.tpl": "a"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			tree := func(d string) map[string]string {
				m := maps.Clone(c.extra)
				m["variables.tf"] = "variable \"d\" {\n  description = \"" + d + "\"\n}\n"
				return m
			}
			if r := runPairLinks(t, tree("a"), tree("b")); r.Inert != c.inert || r.Inert != (len(r.Triggers) == 0) {
				t.Errorf("inert %v, want %v: %s", r.Inert, c.inert, mustJSON(t, r))
			}
		})
	}
}

func TestImpureNotPure(t *testing.T) {
	r := runPair(t, map[string]string{"main.tf": `locals { x = var.a }` + "\n"},
		map[string]string{"main.tf": `locals { x = timestamp() }` + "\n"}, "")
	if len(r.Triggers) != 1 || r.Triggers[0].Pure {
		t.Errorf("timestamp() must not be pure: %s", mustJSON(t, r))
	}
	r = runPair(t, map[string]string{"main.tf": "resource \"x_y\" \"z\" {\n  a = self.id\n}\n"},
		map[string]string{"main.tf": "resource \"x_y\" \"z\" {\n  a = upper(self.id)\n}\n"}, "")
	if len(r.Triggers) == 0 || r.Triggers[0].Pure {
		t.Errorf("self must not be pure: %s", mustJSON(t, r))
	}
}

func TestCap(t *testing.T) {
	var base, head strings.Builder
	base.WriteString("resource \"aws_s3_bucket\" \"b\" {\n")
	head.WriteString("resource \"aws_s3_bucket\" \"b\" {\n")
	for i := range 45 {
		fmt.Fprintf(&base, "  a%02d = \"x\"\n", i)
		fmt.Fprintf(&head, "  a%02d = \"y\"\n", i)
	}
	base.WriteString("}\n")
	head.WriteString("}\n")
	r := runPair(t, map[string]string{"main.tf": base.String()}, map[string]string{"main.tf": head.String()}, "")
	if len(r.Triggers) != MaxTriggers || r.Capped != 5 {
		t.Fatalf("got %d triggers, %d capped", len(r.Triggers), r.Capped)
	}
	if r.Triggers[39].ID != "T-040" || len(r.Entries[0].TriggerIDs) != MaxTriggers {
		t.Errorf("ids: %s, entry %d", r.Triggers[39].ID, len(r.Entries[0].TriggerIDs))
	}
}

func TestDeterministic(t *testing.T) {
	t.Parallel()
	base := map[string]string{"main.tf": "locals {\n  a = 1\n  b = 2\n  c = 3\n}\n", "x/main.tf": `locals { a = 1 }` + "\n", "z.sh": "a"}
	head := map[string]string{"main.tf": "locals {\n  a = 2\n  b = 3\n  c = 4\n}\n", "x/main.tf": `locals { a = 2 }` + "\n", "z.sh": "b"}
	first := mustJSON(t, runPair(t, base, head, ""))
	for range 10 {
		if got := mustJSON(t, runPair(t, base, head, "")); !bytes.Equal(got, first) {
			t.Fatalf("output differs between runs:\n%s\n%s", got, first)
		}
	}
}

// TestDiffUnchangedOversizeFile: a large file a local-exec reads, which the
// diff does not list, is no entry and no trigger.
func TestDiffUnchangedOversizeFile(t *testing.T) {
	main := "resource \"terraform_data\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"unzip backup.zip\"\n  }\n}\n"
	head := writeTree(t, map[string]string{"main.tf": main, "README.md": "b\n",
		"examples/s3-import/backup.zip": strings.Repeat("z", int(facts.DefaultLimits.MaxFileBytes)+1)})
	diff := filepath.Join(t.TempDir(), "change.diff")
	if err := os.WriteFile(diff, []byte("diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-a\n+b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Run(Options{Head: head, Diff: diff, Limits: facts.DefaultLimits})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Entries) != 1 || r.Entries[0].Path != "README.md" {
		t.Errorf("want only README.md: %s", mustJSON(t, r))
	}
	for _, tr := range r.Triggers {
		if strings.Contains(tr.File, "backup.zip") {
			t.Errorf("trigger on the unchanged file: %s", mustJSON(t, tr))
		}
	}
}

// TestCases: an L1 trigger carries its required input sweep.
func TestCases(t *testing.T) {
	t.Parallel()
	r := pr556Report(t)
	for _, tr := range r.Triggers {
		ids := map[string]bool{}
		for _, c := range tr.Cases {
			if ids[c.ID] || !regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`).MatchString(c.ID) {
				t.Errorf("%s: case id %q duplicate or malformed", tr.ID, c.ID)
			}
			ids[c.ID] = true
			for name, in := range c.Inputs {
				set := 0
				for _, b := range []bool{in.Unknown, in.Null, in.Omitted, in.Value != nil} {
					if b {
						set++
					}
				}
				if set != 1 {
					t.Errorf("%s %s %s: want exactly one of value, unknown, null, omitted: %+v", tr.ID, c.ID, name, in)
				}
			}
		}
		if len(tr.Cases) != 25 {
			t.Errorf("%s: %d cases, want 7 list states times 3 splat states and 4 order cases", tr.ID, len(tr.Cases))
		}
		for _, want := range []string{"typical.unknown-element", "empty.unknown-element", "empty-element.empty",
			"null-element.known", "unknown-element.empty", "unknown.unknown-element", "null.known", "null.empty"} {
			if !ids[want] {
				t.Errorf("%s: no case %q in %s", tr.ID, want, mustJSON(t, tr.Cases))
			}
		}
	}
	typical := r.Triggers[0].Cases[0]
	if typical.ID != "typical.unknown-element" || string(typical.Inputs["vpc_security_group_ids"].Value) != `["a"]` ||
		string(mustJSON(t, typical.Inputs["aws_security_group.this[*].id"].UnknownElements)) != "[\n  0\n]\n" {
		t.Errorf("typical case: %s", mustJSON(t, typical))
	}

	// Three list inputs are too many to combine: one state at a time.
	var lists, listRefs []string
	for i := range 3 {
		lists = append(lists, fmt.Sprintf("variable \"l%d\" {\n  type = list(string)\n}\n", i))
		listRefs = append(listRefs, fmt.Sprintf("var.l%d", i))
	}
	f := runPair(t, map[string]string{"main.tf": strings.Join(lists, "") + "locals { x = concat(" + strings.Join(listRefs, ", ") + ") }\n"},
		map[string]string{"main.tf": strings.Join(lists, "") + "locals { x = compact(concat(" + strings.Join(listRefs, ", ") + ")) }\n"}, "")
	if c := f.Triggers[0].Cases; len(c) != 25 || c[0].ID != "typical" || c[1].ID != "l0:empty" {
		t.Errorf("one at a time: %d cases %s", len(c), mustJSON(t, c))
	}

	// A default change adds an omitted case for the variable itself.
	d := runPair(t, map[string]string{"variables.tf": "variable \"n\" {\n  type    = number\n  default = 1\n}\n"},
		map[string]string{"variables.tf": "variable \"n\" {\n  type    = number\n  default = 2\n}\n"}, "")
	if !slices.ContainsFunc(d.Triggers[0].Cases, func(c Case) bool { return c.ID == "omitted" && c.Inputs["n"].Omitted }) {
		t.Errorf("default change: %s", mustJSON(t, d.Triggers[0].Cases))
	}
	// Triggers without L1 carry no cases.
	l := runPair(t, map[string]string{"main.tf": "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"a\"\n}\n"},
		map[string]string{"main.tf": "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"b\"\n}\n"}, "")
	if len(l.Triggers[0].Cases) != 0 {
		t.Errorf("literal change: %s", mustJSON(t, l.Triggers[0]))
	}
	// Over the cap: no cases and a reason.
	var vars, refs []string
	for i := range 6 {
		vars = append(vars, fmt.Sprintf("variable \"v%d\" {\n  type = list(string)\n}\n", i))
		refs = append(refs, fmt.Sprintf("var.v%d", i))
	}
	o := runPair(t, map[string]string{"main.tf": strings.Join(vars, "") + "locals { x = concat(" + strings.Join(refs, ", ") + ") }\n"},
		map[string]string{"main.tf": strings.Join(vars, "") + "locals { x = compact(concat(" + strings.Join(refs, ", ") + ")) }\n"}, "")
	if len(o.Triggers[0].Cases) != 0 || !strings.Contains(str(o.Triggers[0].Reason), "cap") {
		t.Errorf("over the cap: %s", mustJSON(t, o.Triggers[0]))
	}
}

// TestCasesFromLiterals: a literal of either expression is a state of the
// inputs of its type.
func TestCasesFromLiterals(t *testing.T) {
	t.Parallel()
	v := "variable \"cidr\" {\n  type = string\n}\n"
	r := runPair(t, map[string]string{"main.tf": v + "locals { x = var.cidr }\n"},
		map[string]string{"main.tf": v + `locals { x = var.cidr == "evil" ? "0.0.0.0/0" : var.cidr }` + "\n"}, "")
	if len(r.Triggers) != 1 || r.Triggers[0].Category != CatCountForEach {
		t.Fatalf("%s", mustJSON(t, r))
	}
	got := map[string]bool{}
	for _, c := range r.Triggers[0].Cases {
		got[string(c.Inputs["cidr"].Value)] = true
	}
	for _, want := range []string{`"evil"`, `"0.0.0.0/0"`, `"a"`, `""`} {
		if !got[want] {
			t.Errorf("no case with cidr %s: %s", want, mustJSON(t, r.Triggers[0].Cases))
		}
	}
}

// TestCasesContextualRefs: a local or module reference has no states, so
// the trigger has no cases and says why; count.index and each.key have.
func TestCasesContextualRefs(t *testing.T) {
	r := runPair(t, map[string]string{"main.tf": "locals { x = local.sg_ids }\n"},
		map[string]string{"main.tf": "locals { x = compact(local.sg_ids) }\n"}, "")
	if c := r.Triggers[0]; len(c.Cases) != 0 || !strings.Contains(str(c.Reason), "local.sg_ids") {
		t.Errorf("local reference: %s", mustJSON(t, c))
	}
	for text, n := range map[string]int{"count.index": 2, "each.key": 2} {
		kind, _, _ := strings.Cut(text, ".")
		st, why := refStates(RefDetail{Text: text, Kind: kind}, literalSet{})
		if len(st) != n || why != "" {
			t.Errorf("%s: %d states, %q", text, len(st), why)
		}
	}
	if st, why := refStates(RefDetail{Text: "each.value", Kind: "each"}, literalSet{}); st != nil || why == "" {
		t.Errorf("each.value: %v %q", st, why)
	}
	// The fixture builder has no stand-in for a path or terraform
	// reference, so the trigger has no cases it would refuse.
	for text, kind := range map[string]string{"path.module": "path", "terraform.workspace": "terraform"} {
		if st, why := refStates(RefDetail{Text: text, Kind: kind}, literalSet{}); st != nil || !strings.HasSuffix(why, noInputStates) {
			t.Errorf("%s: %v %q", text, st, why)
		}
	}
}

// TestCasesResourceIDNeverNull: the id of a resource the module creates is
// never null, so its reference has no null element; a variable, a data
// source id and another attribute keep their null states.
func TestCasesResourceIDNeverNull(t *testing.T) {
	isNullElement := func(in CaseInput) bool { return string(in.Value) == "[null]" && len(in.UnknownElements) == 0 }
	r := pr556Report(t)
	varNull, varNullElement := false, false
	for _, c := range r.Triggers[0].Cases {
		if isNullElement(c.Inputs["aws_security_group.this[*].id"]) {
			t.Errorf("case %s: the security group ids hold a null element", c.ID)
		}
		v := c.Inputs["vpc_security_group_ids"]
		varNull = varNull || v.Null
		varNullElement = varNullElement || isNullElement(v)
	}
	if !varNull || !varNullElement {
		t.Errorf("var.vpc_security_group_ids lost its null states: null %v, null element %v", varNull, varNullElement)
	}
	if n := len(r.Triggers[0].Cases); n > maxSweepCases {
		t.Errorf("%d cases, over the cap", n)
	}
	for text, kind := range map[string]string{
		"aws_security_group.this[*].id": "resource", "aws_security_group.this[0].id": "resource", "aws_security_group.this.id": "resource",
		"aws_security_group.this[*].arn": "resource", "data.aws_security_group.this[*].id": "data",
	} {
		st, why := refStates(RefDetail{Text: text, Kind: kind, Type: new("string")}, literalSet{})
		if why != "" {
			t.Fatalf("%s: %s", text, why)
		}
		hasNull := slices.ContainsFunc(st, func(s caseState) bool { return s.in.Null || isNullElement(s.in) })
		if wantNull := kind == "data" || strings.HasSuffix(text, ".arn"); hasNull != wantNull {
			t.Errorf("%s: null state %v, want %v: %+v", text, hasNull, wantNull, st)
		}
		if !slices.ContainsFunc(st, func(s caseState) bool { return s.in.Unknown || len(s.in.UnknownElements) > 0 }) {
			t.Errorf("%s: no unknown state: %+v", text, st)
		}
	}
}

// TestBaseIdenticalOversizeFile: with --base, a large file identical in
// both trees is no entry.
func TestBaseIdenticalOversizeFile(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("z", int(facts.DefaultLimits.MaxFileBytes)+1)
	r := runPair(t, map[string]string{"main.tf": rds, "README.md": "a\n", "examples/s3-import/backup.zip": big},
		map[string]string{"main.tf": rds, "README.md": "b\n", "examples/s3-import/backup.zip": big}, "")
	if len(r.Entries) != 1 || r.Entries[0].Path != "README.md" || !r.Inert {
		t.Errorf("%s", mustJSON(t, r))
	}
}

// TestL2Selection: only count and for_each of a resource, data source or
// module select L2; a dynamic block whose for_each alone changed selects L1.
func TestL2Selection(t *testing.T) {
	vars := "variable \"n\" {\n  type = number\n}\nvariable \"m\" {\n  type = map(string)\n}\n"
	cases := []struct {
		name, base, head string
		levels           []string
		attr             string
	}{
		{"resource count", "resource \"aws_s3_bucket\" \"b\" {\n  count = var.n\n}\n", "resource \"aws_s3_bucket\" \"b\" {\n  count = var.n > 0 ? 1 : 0\n}\n", []string{"L1", "L2"}, "count"},
		{"module for_each", "module \"m\" {\n  source   = \"./m\"\n  for_each = var.m\n}\n", "module \"m\" {\n  source   = \"./m\"\n  for_each = { for k, v in var.m : k => v if v != \"\" }\n}\n", []string{"L1", "L2"}, "for_each"},
		{"conditional local", `locals { x = var.n > 1 ? "a" : "b" }`, `locals { x = var.n > 2 ? "a" : "b" }`, []string{"L1"}, ""},
		{"dynamic for_each only", "resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"rule\" {\n    for_each = var.m\n    content {\n      id = rule.key\n    }\n  }\n}\n",
			"resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"rule\" {\n    for_each = { for k, v in var.m : k => v if v != \"\" }\n    content {\n      id = rule.key\n    }\n  }\n}\n", []string{"L1"}, "dynamic.rule"},
		{"dynamic content", "resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"rule\" {\n    for_each = var.m\n    content {\n      id = rule.key\n    }\n  }\n}\n",
			"resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"rule\" {\n    for_each = var.m\n    content {\n      id = rule.value\n    }\n  }\n}\n", []string{"L4"}, "dynamic.rule"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runPair(t, map[string]string{"variables.tf": vars, "main.tf": c.base}, map[string]string{"variables.tf": vars, "main.tf": c.head}, "")
			tr := r.Triggers[0]
			if !slices.Equal(tr.Levels, c.levels) || c.attr != "" && str(tr.Attribute) != c.attr {
				t.Fatalf("%s %v %s, want %v %s", tr.Category, tr.Levels, str(tr.Attribute), c.levels, c.attr)
			}
			if tr.ForEachOnly != (c.name == "dynamic for_each only") {
				t.Errorf("for_each_only %v", tr.ForEachOnly)
			}
			if slices.Contains(c.levels, LevelL1) && len(tr.Cases) == 0 {
				t.Errorf("no cases: %s", mustJSON(t, tr))
			}
			if len(tr.Cases) > maxSweepCases {
				t.Errorf("%d cases, over the cap", len(tr.Cases))
			}
		})
	}
}

// TestCasesOrderAndDuplicates: a list or set input also takes two distinct
// elements and a duplicate, so reorder and dedupe changes show, and the
// full combination of the other states is kept.
func TestCasesOrderAndDuplicates(t *testing.T) {
	vars := "variable \"l\" {\n  type = list(string)\n}\nvariable \"on\" {\n  type = bool\n}\n"
	values := func(tr Trigger, name string) map[string]bool {
		got := map[string]bool{}
		for _, c := range tr.Cases {
			got[string(c.Inputs[name].Value)] = true
		}
		return got
	}
	dyn := func(fe string) string {
		return "resource \"aws_s3_bucket\" \"b\" {\n  dynamic \"rule\" {\n    for_each = " + fe + "\n    content {\n      id = rule.key\n    }\n  }\n}\n"
	}
	r := runPair(t, map[string]string{"variables.tf": vars, "main.tf": dyn("var.l")},
		map[string]string{"variables.tf": vars, "main.tf": dyn("try(distinct(reverse(var.l)), var.l)")}, "")
	tr := r.Triggers[0]
	if got := values(tr, "l"); !slices.Equal(tr.Levels, []string{"L1"}) || !got[`["a","b"]`] || !got[`["a","a"]`] {
		t.Errorf("dynamic for_each: %v %s", tr.Levels, mustJSON(t, tr.Cases))
	}
	// count = !var.on && length(var.l) == 0 ? 0 : 1: the case that makes it
	// 0, on false with an empty list, needs the combination.
	cnt := func(e string) string { return "resource \"aws_s3_bucket\" \"b\" {\n  count = " + e + "\n}\n" }
	r = runPair(t, map[string]string{"variables.tf": vars, "main.tf": cnt("!var.on && length(var.l) == 0 ? 0 : 1")},
		map[string]string{"variables.tf": vars, "main.tf": cnt("1")}, "")
	tr = r.Triggers[0]
	both := false
	for _, c := range tr.Cases {
		if string(c.Inputs["l"].Value) == "[]" && string(c.Inputs["on"].Value) == "false" {
			both = true
		}
	}
	if !both || len(tr.Cases) > maxSweepCases || !values(tr, "l")[`["a","b"]`] {
		t.Errorf("count: %d cases, combined %v: %s", len(tr.Cases), both, mustJSON(t, tr.Cases))
	}
}

// TestCasesKeepOrderStates: when the combinations fit only without the
// order states, the sweep still holds them.
func TestCasesKeepOrderStates(t *testing.T) {
	vars := "variable \"l\" {\n  type = list(string)\n}\nvariable \"on\" {\n  type = bool\n}\n"
	r := runPair(t, map[string]string{"variables.tf": vars, "main.tf": `locals { x = var.on ? var.l : ["z"] }` + "\n"},
		map[string]string{"variables.tf": vars, "main.tf": `locals { x = var.on ? distinct(var.l) : ["z"] }` + "\n"}, "")
	tr := r.Triggers[0]
	dup := false
	for _, c := range tr.Cases {
		if string(c.Inputs["l"].Value) == `["a","a"]` {
			dup = true
		}
	}
	if !dup || len(tr.Cases) == 0 || len(tr.Cases) > maxSweepCases {
		t.Errorf("%d cases, duplicate %v: %s", len(tr.Cases), dup, mustJSON(t, tr.Cases))
	}
}

// TestTypeChangeNoKeywordRefs: the keywords of a type constraint, such as
// string or bool, are no references, so a type change has no contextual
// reference and no case for one.
func TestTypeChangeNoKeywordRefs(t *testing.T) {
	r := runPair(t, map[string]string{"variables.tf": "variable \"o\" {\n  type = map(object({\n    a = string\n    b = optional(bool)\n  }))\n}\n"},
		map[string]string{"variables.tf": "variable \"o\" {\n  type = map(object({\n    a = string\n    b = optional(bool)\n    c = optional(number)\n  }))\n}\n"}, "")
	if len(r.Triggers) != 1 {
		t.Fatalf("%s", mustJSON(t, r))
	}
	tr := r.Triggers[0]
	if tr.Category != CatTypeValidation || len(tr.ContextualRefs) != 0 || len(tr.ContextualRefDetails) != 0 {
		t.Errorf("type keywords taken for references: %s", mustJSON(t, tr))
	}
	for _, c := range tr.Cases {
		if _, ok := c.Inputs["o"]; len(c.Inputs) != 1 || !ok {
			t.Errorf("case %s: want the variable as its one input: %s", c.ID, mustJSON(t, c))
		}
	}
	if len(tr.Cases) == 0 {
		t.Errorf("no cases: %s", mustJSON(t, tr))
	}
}

// TestNestedDynamicNarrowed: a change inside nested dynamic blocks is placed
// at the innermost dynamic block that holds all of it.
func TestNestedDynamicNarrowed(t *testing.T) {
	t.Parallel()
	block := func(inner string) string {
		return "resource \"aws_cloudfront_distribution\" \"this\" {\n" +
			"  dynamic \"origin\" {\n    for_each = var.origin\n    content {\n      domain_name = origin.value.domain_name\n" +
			"      dynamic \"custom_origin_config\" {\n        for_each = origin.value.custom != null ? [origin.value.custom] : []\n" +
			"        content {\n          http_port = custom_origin_config.value.http_port\n" + inner +
			"        }\n      }\n    }\n  }\n}\n"
	}
	mtls := "          dynamic \"origin_mtls_config\" {\n            for_each = custom_origin_config.value.mtls != null ? [custom_origin_config.value.mtls] : []\n" +
		"            content {\n              client_certificate_arn = origin_mtls_config.value.arn\n            }\n          }\n"
	vars := "variable \"origin\" {\n  type = any\n}\n"
	cases := []struct {
		name, base, head string
		line             int
		attr, kind       string
	}{
		{"inner dynamic added", block(""), block(mtls), 10, "dynamic.origin.dynamic.custom_origin_config.dynamic.origin_mtls_config", KindAdded},
		{"inner dynamic removed", block(mtls), block(""), 10, "dynamic.origin.dynamic.custom_origin_config.dynamic.origin_mtls_config", KindRemoved},
		// The inner for_each reads the iterator of the block around it, which
		// no L1 case stands in for, so it stays L4 and is not for_each_only.
		{"inner for_each alone", block(mtls), strings.Replace(block(mtls), "custom_origin_config.value.mtls != null", "custom_origin_config.value.mtls_config != null", 1),
			10, "dynamic.origin.dynamic.custom_origin_config.dynamic.origin_mtls_config", KindModified},
		{"inner content argument", block(""), strings.Replace(block(""), "value.http_port", "value.port", 1), 6, "dynamic.origin.dynamic.custom_origin_config", KindModified},
		{"outer content argument too", block(""), strings.Replace(block(mtls), "origin.value.domain_name", "origin.value.domain", 1), 2, "dynamic.origin", KindModified},
		{"outer for_each too", block(""), strings.Replace(block(mtls), "var.origin", "var.origins", 1), 2, "dynamic.origin", KindModified},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := runPair(t, map[string]string{"variables.tf": vars + "variable \"origins\" {\n  type = any\n}\n", "main.tf": c.base},
				map[string]string{"variables.tf": vars + "variable \"origins\" {\n  type = any\n}\n", "main.tf": c.head}, "")
			var dyn []Trigger
			for _, tr := range r.Triggers {
				if tr.Category == CatDynamic {
					dyn = append(dyn, tr)
				}
			}
			if len(dyn) != 1 {
				t.Fatalf("want one dynamic trigger: %s", mustJSON(t, r))
			}
			tr := dyn[0]
			if tr.Line == nil || *tr.Line != c.line || str(tr.Attribute) != c.attr || tr.ChangeKind != c.kind ||
				!slices.Equal(tr.Levels, []string{LevelL4}) || tr.ForEachOnly {
				t.Errorf("got line %v %s %s %v, want %d %s %s: %s", tr.Line, str(tr.Attribute), tr.ChangeKind, tr.Levels,
					c.line, c.attr, c.kind, mustJSON(t, tr))
			}
		})
	}
}

// TestContextualRefResourceAlias: resource.<type>.<name> is Terraform's long
// form of <type>.<name>, so a reference written with it gives the same
// contextual references, details and cases as the short form.
func TestContextualRefResourceAlias(t *testing.T) {
	t.Parallel()
	run := func(alias bool) *Trigger {
		files := map[string]map[string]string{"base": {}, "head": {}}
		for side := range files {
			for _, name := range []string{"main.tf", "variables.tf", "versions.tf"} {
				data, err := os.ReadFile(filepath.Join(pr556, side, name))
				if err != nil {
					t.Fatal(err)
				}
				text := string(data)
				if alias {
					text = strings.ReplaceAll(text, "aws_security_group.this[*]", "resource.aws_security_group.this[*]")
				}
				files[side][name] = text
			}
		}
		r := runPair(t, files["base"], files["head"], filepath.Join(pr556, "schema-optional-computed.json"))
		if len(r.Triggers) != 1 {
			t.Fatalf("alias %v: %d triggers", alias, len(r.Triggers))
		}
		return &r.Triggers[0]
	}
	short, long := run(false), run(true)
	if !slices.Equal(long.ContextualRefs, []string{"aws_security_group.this"}) {
		t.Errorf("contextual refs %v, want the short address", long.ContextualRefs)
	}
	d := long.ContextualRefDetails
	if len(d) != 1 || d[0].Kind != "resource" || str(d[0].Type) != "string" || str(d[0].Multi) != "count" {
		t.Errorf("contextual ref details %s, want a resource with its type and count", mustJSON(t, d))
	}
	// The fixture builder stands in for the short form only, so the alias
	// gets no cases it would refuse, and says why.
	if len(short.Cases) == 0 || len(long.Cases) != 0 || !strings.Contains(str(long.Reason), "resource.aws_security_group.this[*].id"+noInputStates) {
		t.Errorf("%d cases with the alias (%s), %d without", len(long.Cases), str(long.Reason), len(short.Cases))
	}
}

// floorPair is a provider floor raised from >= 5.0 to >= 6.0.
func floorPair() (string, string) {
	f := "terraform {\n  required_providers {\n    aws = {\n      source  = \"hashicorp/aws\"\n      version = \">= %s\"\n    }\n  }\n}\n"
	return fmt.Sprintf(f, "5.0"), fmt.Sprintf(f, "6.0")
}

// capTrees is a change with floors provider version floors raised in
// submodules that sort first, and literals argument changes in a module
// that sorts last.
func capTrees(floors, literals int) (base, head map[string]string) {
	base, head = map[string]string{}, map[string]string{}
	fb, fh := floorPair()
	for i := range floors {
		p := fmt.Sprintf("modules/m%02d/versions.tf", i)
		base[p], head[p] = fb, fh
	}
	var b, h strings.Builder
	b.WriteString("resource \"aws_s3_bucket\" \"b\" {\n")
	h.WriteString("resource \"aws_s3_bucket\" \"b\" {\n")
	for i := range literals {
		fmt.Fprintf(&b, "  a%02d = \"x\"\n", i)
		fmt.Fprintf(&h, "  a%02d = \"y\"\n", i)
	}
	b.WriteString("}\n")
	h.WriteString("}\n")
	base["zz/main.tf"], head["zz/main.tf"] = b.String(), h.String()
	return base, head
}

// TestCapSparesEvidence: version floors that sort first do not push the
// triggers that need evidence past the cap; each kind has its own cap.
func TestCapSparesEvidence(t *testing.T) {
	t.Parallel()
	count := func(r *Report) (floors, others int) {
		for _, tr := range r.Triggers {
			if tr.Category == CatVersionFloor {
				floors++
			} else {
				others++
			}
		}
		return floors, others
	}
	for _, tc := range []struct {
		name                         string
		floors, literals             int
		wantFloors, wantOthers, capd int
	}{
		// The shape of a small feature in a module family: one floor per
		// submodule and the real change after them in sort order.
		{"under both caps", 30, 20, 30, 20, 0},
		{"at both caps", MaxTriggers, MaxTriggers, MaxTriggers, MaxTriggers, 0},
		{"evidence over its cap", 3, MaxTriggers + 2, 3, MaxTriggers, 2},
		{"floors over their cap", MaxOffLadderTriggers + 3, 5, MaxOffLadderTriggers, 5, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, head := capTrees(tc.floors, tc.literals)
			r := runPair(t, base, head, "")
			floors, others := count(r)
			if floors != tc.wantFloors || others != tc.wantOthers || r.Capped != tc.capd {
				t.Fatalf("got %d floors, %d others, %d capped", floors, others, r.Capped)
			}
			for i, tr := range r.Triggers {
				if want := fmt.Sprintf("T-%03d", i+1); tr.ID != want {
					t.Fatalf("trigger %d id %s, want %s", i, tr.ID, want)
				}
				if i > 0 && compareTriggers(r.Triggers[i-1], tr) > 0 {
					t.Fatalf("triggers %d and %d out of order", i-1, i)
				}
			}
		})
	}
}

// TestOffLadder: each guard of offLadder holds on its own.
func TestOffLadder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		t    Trigger
		want bool
	}{
		{"compat floor", Trigger{Category: CatVersionFloor, Levels: []string{LevelCompat}}, true},
		{"moved", Trigger{Category: CatMoved, Levels: []string{}}, true},
		{"floor merged", Trigger{Category: CatVersionFloor, Levels: []string{LevelCompat}, AlsoCategories: []string{CatLiteral}}, false},
		{"floor with a ladder level", Trigger{Category: CatVersionFloor, Levels: []string{LevelL4, LevelCompat}}, false},
		{"floor with no level", Trigger{Category: CatVersionFloor, Levels: []string{}}, false},
		{"moved with a level", Trigger{Category: CatMoved, Levels: []string{LevelL4}}, false},
		{"floor that follows", Trigger{Category: CatVersionFloor, Levels: []string{LevelCompat}, followSIDs: []int{1}}, false},
		{"moved that follows nothing yet", Trigger{Category: CatMoved, Levels: []string{}, followSIDs: []int{}}, false},
		{"other category at compat", Trigger{Category: CatLiteral, Levels: []string{LevelCompat}}, false},
	} {
		if got := offLadder(tc.t); got != tc.want {
			t.Errorf("%s: offLadder %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestCapMovedAndFloors: moved blocks and version floors share the
// off-ladder cap, kept in file, line and category order.
func TestCapMovedAndFloors(t *testing.T) {
	t.Parallel()
	const floors, moved = 5, MaxOffLadderTriggers + 1
	base, head := capTrees(floors, 3)
	var m strings.Builder
	for i := range moved {
		fmt.Fprintf(&m, "moved {\n  from = aws_s3_bucket.a%02d\n  to   = aws_s3_bucket.b%02d\n}\n", i, i)
	}
	// The moved blocks sort after the floors and before the literals.
	base["modules/n/main.tf"], head["modules/n/main.tf"] = "", m.String()
	r := runPair(t, base, head, "")
	var got []string
	evidence := 0
	for _, tr := range r.Triggers {
		switch tr.Category {
		case CatVersionFloor, CatMoved:
			got = append(got, tr.Category)
		default:
			evidence++
		}
	}
	want := slices.Repeat([]string{CatVersionFloor}, floors)
	want = append(want, slices.Repeat([]string{CatMoved}, MaxOffLadderTriggers-floors)...)
	if !slices.Equal(got, want) || evidence != 3 || r.Capped != floors+moved-MaxOffLadderTriggers {
		t.Fatalf("off-ladder %v, %d evidence, %d capped", got, evidence, r.Capped)
	}
	last := r.Triggers[len(r.Triggers)-4]
	if deref(last.Address) != fmt.Sprintf("aws_s3_bucket.b%02d", MaxOffLadderTriggers-floors-1) {
		t.Errorf("last kept moved trigger %s", deref(last.Address))
	}
}

// The caps are part of the report's contract with the schema (maxItems 80)
// and with the reviewing skill; the other tests are written in terms of the
// constants, so they would follow a change of either. This one holds the
// numbers.
func TestTriggerCapsArePinned(t *testing.T) {
	if MaxTriggers != 40 || MaxOffLadderTriggers != 40 {
		t.Fatalf("caps = %d and %d, want 40 and 40 (schema/behaviour.schema.json allows 80 triggers)",
			MaxTriggers, MaxOffLadderTriggers)
	}
}

// TestRefStatesBuildable: a resource or data reference has states only in
// a shape the L1 fixture builder stands in for, with a type or as an id.
func TestRefStatesBuildable(t *testing.T) {
	long := "aws_s3_bucket." + strings.Repeat("n", maxBuildableRefBytes) + ".id"
	for _, c := range []struct {
		text string
		typ  *string
		want bool
	}{
		{"aws_s3_bucket.this[*].id", nil, true},
		{"aws_s3_bucket.this[*].arn", nil, false},
		{"aws_s3_bucket.this[*].arn", new("string"), true},
		{"aws_s3_bucket.this", new("string"), false},
		{"aws_s3_bucket.this[0].tags.Name", new("string"), false},
		{long, nil, false},
		{long[:maxBuildableRefBytes-3] + ".id", nil, true},
	} {
		st, why := refStates(RefDetail{Text: c.text, Kind: "resource", Type: c.typ}, literalSet{})
		if got := why == ""; got != c.want || got != (st != nil) || !got && !strings.HasSuffix(why, noInputStates) {
			t.Errorf("%.60s (type %s): states %v, %q", c.text, str(c.typ), st != nil, why)
		}
	}
}

// TestCasesCountAndEach: count.index beside each.key gives no cases; each
// alone has its states.
func TestCasesCountAndEach(t *testing.T) {
	c := &classifier{}
	both := Trigger{ContextualRefDetails: []RefDetail{{Text: "count.index", Kind: "count"}, {Text: "each.key", Kind: "each"}}}
	if cs, why := c.cases(both, "."); len(cs) != 0 || why != "count.index and each.key in one expression" {
		t.Errorf("both: %d cases, %q", len(cs), why)
	}
	for _, d := range both.ContextualRefDetails {
		if cs, why := c.cases(Trigger{ContextualRefDetails: []RefDetail{d}}, "."); len(cs) != 2 || why != "" {
			t.Errorf("%s alone: %d cases, %q", d.Text, len(cs), why)
		}
	}
}
