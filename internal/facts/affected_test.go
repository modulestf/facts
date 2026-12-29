package facts

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// affectedHead is a module with a root, a submodule and examples that call
// them by local path, transitively, and by registry and git source.
var affectedHead = map[string]string{
	"main.tf":                      "resource \"null_resource\" \"this\" {}\n",
	"README.md":                    "# module\n",
	".github/workflows/ci.yml":     "on: push\n",
	"modules/sub/main.tf":          "resource \"null_resource\" \"sub\" {}\n",
	"modules/sub/README.md":        "# sub\n",
	"modules/sub/files/run.py":     "print(1)\n",
	"examples/complete/main.tf":    "module \"this\" {\n  source = \"../../\"\n}\n",
	"examples/complete/README.md":  "# complete\n",
	"examples/sub/main.tf":         "module \"sub\" {\n  source = \"../../modules/sub\"\n}\n",
	"examples/chain/main.tf":       "module \"local\" {\n  source = \"./local\"\n}\n",
	"examples/chain/local/main.tf": "module \"root\" {\n  source = \"../../../\"\n}\n",
	"examples/registry/main.tf": "module \"vpc\" {\n  source  = \"terraform-aws-modules/vpc/aws\"\n  version = \"6.0.0\"\n}\n" +
		"module \"git\" {\n  source = \"git::https://example.com/m.git?ref=v1\"\n}\n",
}

// with returns a copy of files with the given paths set, or removed when the
// value is "".
func with(files map[string]string, set map[string]string) map[string]string {
	out := maps.Clone(files)
	for p, v := range set {
		if v == "" {
			delete(out, p)
		} else {
			out[p] = v
		}
	}
	return out
}

func runAffected(t *testing.T, head, base map[string]string) *AffectedReport {
	t.Helper()
	o := AffectedOptions{Head: writeTree(t, head), Limits: DefaultLimits}
	if base != nil {
		o.Base = writeTree(t, base)
	}
	r, err := Affected(o)
	if err != nil {
		t.Fatal(err)
	}
	checkAffectedSchema(t, r)
	return r
}

func checkAffectedSchema(t *testing.T, r *AffectedReport) {
	t.Helper()
	if errs := loadSchemas(t).Validate("affected.schema.json", decodeJSON(t, mustJSON(t, r))); len(errs) > 0 {
		t.Errorf("report does not match affected.schema.json: %v", errs)
	}
}

// pairs renders the examples as "reason dir" in order.
func pairs(r *AffectedReport) []string {
	var out []string
	for _, e := range r.Examples {
		out = append(out, e.Reason+" "+e.Dir)
	}
	return out
}

func wantAffected(t *testing.T, r *AffectedReport, inert bool, fallback string, examples ...string) {
	t.Helper()
	if r.Inert != inert {
		t.Errorf("inert = %v, want %v", r.Inert, inert)
	}
	got := ""
	if r.Fallback != nil {
		got = *r.Fallback
	}
	if got != fallback {
		t.Errorf("fallback = %q, want %q", got, fallback)
	}
	if !slices.Equal(pairs(r), examples) {
		t.Errorf("examples = %q, want %q", pairs(r), examples)
	}
}

func TestAffectedSelection(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		set      map[string]string // head changes against affectedHead as base
		inert    bool
		examples []string
	}{
		"touched example": {
			set:      map[string]string{"examples/sub/main.tf": affectedHead["examples/sub/main.tf"] + "# edit\n"},
			examples: []string{"touched examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"root change reaches callers transitively, registry and git are not callers": {
			set:      map[string]string{"main.tf": "resource \"null_resource\" \"this\" {\n  triggers = {}\n}\n"},
			examples: []string{"caller examples/chain", "caller examples/complete", "all examples/registry", "all examples/sub"},
		},
		"submodule change": {
			set:      map[string]string{"modules/sub/main.tf": "resource \"null_resource\" \"sub2\" {}\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"nested local module of an example": {
			set:      map[string]string{"examples/chain/local/main.tf": "module \"root\" {\n  source = \"../../..\"\n}\n"},
			examples: []string{"touched examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"non-config file no read site reaches changes no module": {
			set:      map[string]string{"modules/sub/files/run.py": "print(2)\n"},
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"docs only is inert": {
			set:      map[string]string{"README.md": "# changed\n", "modules/sub/README.md": "# changed\n", ".github/workflows/ci.yml": "on: pull_request\n"},
			inert:    true,
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"docs in an example is inert but touched": {
			set:      map[string]string{"examples/complete/README.md": "# changed\n"},
			inert:    true,
			examples: []string{"touched examples/complete", "all examples/chain", "all examples/registry", "all examples/sub"},
		},
		"removed submodule file": {
			set:      map[string]string{"modules/sub/README.md": "", "modules/sub/main.tf": "resource \"null_resource\" \"sub\" {}\n# x\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"lock file is not inert": {
			set:      map[string]string{".terraform.lock.hcl": "# lock\n"},
			examples: []string{"caller examples/chain", "caller examples/complete", "all examples/registry", "all examples/sub"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := runAffected(t, with(affectedHead, tc.set), affectedHead)
			wantAffected(t, r, tc.inert, "", tc.examples...)
			var want []string
			for p := range tc.set {
				want = append(want, p)
			}
			slices.Sort(want)
			if !slices.Equal(r.Changed, want) {
				t.Errorf("changed = %q, want %q", r.Changed, want)
			}
		})
	}
}

// TestAffectedReadSites checks that a docs file some HCL read site reaches
// is not inert, and counts as a change of the module that reads it.
func TestAffectedReadSites(t *testing.T) {
	t.Parallel()
	readme := map[string]string{"README.md": "# changed\n"}
	cases := map[string]struct {
		hcl      map[string]string // set in both trees
		change   map[string]string
		inert    bool
		examples []string
	}{
		"file of path.module": {
			hcl:      map[string]string{"main.tf": "locals {\n  doc = file(\"${path.module}/README.md\")\n}\n"},
			change:   readme,
			examples: []string{"caller examples/chain", "caller examples/complete", "all examples/registry", "all examples/sub"},
		},
		"templatefile with a dynamic path reaches everything": {
			hcl:      map[string]string{"modules/sub/main.tf": "locals {\n  t = templatefile(var.tpl, {})\n}\n"},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"yamldecode of file under a dynamic tail": {
			hcl:      map[string]string{"modules/sub/main.tf": "locals {\n  y = yamldecode(file(\"${path.module}/${var.name}.md\"))\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"dynamic tail under another directory climbs to any file": {
			hcl:      map[string]string{"modules/sub/main.tf": "locals {\n  y = file(\"${path.module}/files/${var.name}\")\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"dynamic tail with another extension does not reach": {
			hcl:      map[string]string{"modules/sub/main.tf": "locals {\n  y = file(\"${path.module}/files/${var.name}.json\")\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			inert:    true,
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"path.module outside a read function": {
			hcl:      map[string]string{"main.tf": "resource \"aws_s3_object\" \"this\" {\n  source = \"${path.module}/README.md\"\n}\n"},
			change:   readme,
			examples: []string{"caller examples/chain", "caller examples/complete", "all examples/registry", "all examples/sub"},
		},
		"relative literal resolves against the root module": {
			hcl:      map[string]string{"examples/complete/main.tf": "module \"this\" {\n  source = \"../../\"\n  doc    = \"README.md\"\n}\n"},
			change:   map[string]string{"examples/complete/README.md": "# changed\n"},
			examples: []string{"touched examples/complete", "all examples/chain", "all examples/registry", "all examples/sub"},
		},
		"local_file filename": {
			hcl:      map[string]string{"modules/sub/main.tf": "data \"local_file\" \"d\" {\n  filename = var.f\n}\n"},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"non-config file goes to the module that reads it": {
			hcl:      map[string]string{"modules/sub/main.tf": "data \"archive_file\" \"z\" {\n  type       = \"zip\"\n  source_dir = \"${path.module}/files\"\n}\n"},
			change:   map[string]string{"modules/sub/files/run.py": "print(2)\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"local-exec command is a shell string that reaches every file": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"null_resource\" \"x\" {\n  provisioner \"local-exec\" {\n    command = \"bash docs/run.sh\"\n  }\n}\n"},
			change:   map[string]string{"docs/run.sh": "echo 2\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a path leaving the tree reaches every file": {
			hcl:      map[string]string{"main.tf": "locals {\n  d = file(\"${path.module}/../clone/README.md\")\n}\n"},
			change:   readme,
			examples: []string{"caller examples/chain", "caller examples/complete", "all examples/registry", "all examples/sub"},
		},
		"file call inside a template templatefile reads": {
			hcl: map[string]string{
				"modules/sub/main.tf":      "locals {\n  u = templatefile(\"${path.module}/tpl/user.tpl\", {})\n}\n",
				"modules/sub/tpl/user.tpl": "x ${file(\"README.md\")}\n",
			},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"template that does not parse reaches every file": {
			hcl: map[string]string{
				"modules/sub/main.tf":      "locals {\n  u = templatefile(\"${path.module}/tpl/user.tpl\", {})\n}\n",
				"modules/sub/tpl/user.tpl": "x ${file(\n",
			},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"binary template is not kept and reaches every file": {
			hcl: map[string]string{
				"modules/sub/main.tf":      "locals {\n  u = templatefile(\"${path.module}/tpl/user.tpl\", {})\n}\n",
				"modules/sub/tpl/user.tpl": "\x00x ${name}\n",
			},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"template with no file call": {
			hcl: map[string]string{
				"modules/sub/main.tf":      "locals {\n  u = templatefile(\"${path.module}/tpl/user.tpl\", {})\n}\n",
				"modules/sub/tpl/user.tpl": "x ${name}\n",
			},
			change:   readme,
			inert:    true,
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"local-exec command": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"null_resource\" \"x\" {\n  provisioner \"local-exec\" {\n    command = local.cmd\n  }\n}\n"},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path of / is no read": {
			hcl: map[string]string{"examples/sub/iam.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\n" +
				"data \"aws_iam_roles\" \"all\" {\n  path_prefix = \"/\"\n}\n"},
			change:   readme,
			inert:    true,
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
		"a module named like an IAM type stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "module \"aws_iam_policy\" {\n  source = \"../../modules/other\"\n  path   = \"/\"\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a path of / on a type that is not IAM stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_demo_widget\" \"w\" {\n  path = \"/\"\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a name of / on an IAM type stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  name = \"/\"\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path read by path stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\nresource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, aws_iam_role.r.path, \"README.md\"])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM role read whole stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\noutput \"role\" {\n  value = aws_iam_role.r\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a path of / on an SSM parameter stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_ssm_parameter\" \"p\" {\n  path = \"/\"\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path that is not / alone stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"README.md\"\n}\n"},
			change:   map[string]string{"README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM policy path in a format call stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_policy\" \"p\" {\n  path = \"/\"\n}\nresource \"aws_s3_object\" \"o\" {\n  source = format(\"%s%s%s\", path.module, aws_iam_policy.p.path, \"README.md\")\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM policy path as a join separator stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_policy\" \"p\" {\n  path = \"/\"\n}\nresource \"aws_s3_object\" \"o\" {\n  source = join(aws_iam_policy.p.path, [path.module, \"README.md\"])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path read by path with the resource prefix stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\nresource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, resource.aws_iam_role.r.path, \"README.md\"])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM role read whole with the resource prefix stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\nlocals {\n  role = resource.aws_iam_role.r\n}\nresource \"aws_s3_object\" \"o\" {\n  source = join(\"\", [path.module, local.role.path, \"README.md\"])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path module argument stays a read site": {
			hcl:      map[string]string{"examples/sub/iam.tf": "module \"policy\" {\n  source = \"terraform-aws-modules/iam/aws//modules/iam-policy\"\n  path   = \"/\"\n}\n"},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a / variable default stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "variable \"sep\" {\n  default = \"/\"\n}\nresource \"aws_s3_object\" \"o\" {\n  source = join(var.sep, [path.module, var.doc])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path with a dynamic part stays a read site": {
			hcl:      map[string]string{"examples/sub/iam.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/${var.team}/\"\n}\n"},
			change:   readme,
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path of path.module and / stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"${path.module}/\"\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"a / inside a function call stays a read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "resource \"aws_s3_object\" \"o\" {\n  source = join(\"/\", [path.module, var.f])\n}\n"},
			change:   map[string]string{"modules/sub/README.md": "# changed\n"},
			examples: []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"an IAM path of / beside a file read": {
			hcl: map[string]string{"examples/sub/iam.tf": "resource \"aws_iam_role\" \"r\" {\n  path = \"/\"\n}\n" +
				"locals {\n  doc = file(\"${path.module}/README.md\")\n}\n"},
			change:   map[string]string{"examples/sub/README.md": "# changed\n"},
			examples: []string{"touched examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"},
		},
		"unrelated read site": {
			hcl:      map[string]string{"modules/sub/main.tf": "locals {\n  p = file(\"${path.module}/policy.json\")\n}\n"},
			change:   readme,
			inert:    true,
			examples: []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			base := with(affectedHead, tc.hcl)
			r := runAffected(t, with(base, tc.change), base)
			wantAffected(t, r, tc.inert, "", tc.examples...)
		})
	}
}

func TestAffectedFallback(t *testing.T) {
	t.Parallel()
	all := []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"}
	cases := map[string]struct {
		hcl      map[string]string
		fallback string
	}{
		"parse error":           {map[string]string{"modules/sub/main.tf": "resource \"x\" {\n"}, FallbackUnparsed},
		"json configuration":    {map[string]string{"modules/sub/extra.tf.json": "{}\n"}, FallbackUnparsed},
		"dynamic module source": {map[string]string{"examples/sub/main.tf": "module \"sub\" {\n  source = \"../../${var.m}\"\n}\n"}, FallbackDynamicSource},
		"module with no source": {map[string]string{"examples/sub/main.tf": "module \"sub\" {\n}\n"}, FallbackDynamicSource},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			base := with(affectedHead, tc.hcl)
			r := runAffected(t, with(base, map[string]string{"README.md": "# changed\n"}), base)
			wantAffected(t, r, false, tc.fallback, all...)
		})
	}
	t.Run("no change input", func(t *testing.T) {
		r := runAffected(t, affectedHead, nil)
		wantAffected(t, r, false, FallbackNoChangeInput, all...)
		if len(r.Changed) != 0 {
			t.Errorf("changed = %q, want none", r.Changed)
		}
	})
}

func TestAffectedNoChange(t *testing.T) {
	r := runAffected(t, affectedHead, affectedHead)
	wantAffected(t, r, true, "", "all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub")
}

func TestAffectedExampleDirs(t *testing.T) {
	t.Parallel()
	t.Run("only first level dirs holding a .tf file", func(t *testing.T) {
		head := with(affectedHead, map[string]string{"examples/notes/README.md": "x\n", "examples/README.md": "x\n"})
		r := runAffected(t, head, head)
		if got := len(r.Examples); got != 4 {
			t.Errorf("examples = %q, want the 4 with a .tf file", pairs(r))
		}
	})
	t.Run("a removed example is not listed", func(t *testing.T) {
		head := with(affectedHead, map[string]string{"examples/sub/main.tf": ""})
		r := runAffected(t, head, affectedHead)
		wantAffected(t, r, false, "", "all examples/chain", "all examples/complete", "all examples/registry")
	})
	t.Run("an unsafe example name is an error", func(t *testing.T) {
		head := with(affectedHead, map[string]string{"examples/bad name/main.tf": "locals {}\n"})
		_, err := Affected(AffectedOptions{Head: writeTree(t, head), Base: writeTree(t, head), Limits: DefaultLimits})
		if err == nil || !strings.Contains(err.Error(), "example") {
			t.Errorf("err = %v, want an example name error", err)
		}
	})
}

// TestAffectedDiff gives the change as a GitHub files list and as a unified
// diff: both rebuild the base and select as --base does.
func TestAffectedDiff(t *testing.T) {
	t.Parallel()
	head := with(affectedHead, map[string]string{"modules/sub/main.tf": "resource \"null_resource\" \"sub2\" {}\n"})
	want := []string{"caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry"}
	diffs := map[string]string{
		"github files list": `[{"filename":"modules/sub/main.tf","status":"modified","additions":1,"deletions":1,` +
			`"patch":"@@ -1 +1 @@\n-resource \"null_resource\" \"sub\" {}\n+resource \"null_resource\" \"sub2\" {}"}]`,
		"unified diff": "diff --git a/modules/sub/main.tf b/modules/sub/main.tf\n--- a/modules/sub/main.tf\n+++ b/modules/sub/main.tf\n" +
			"@@ -1 +1 @@\n-resource \"null_resource\" \"sub\" {}\n+resource \"null_resource\" \"sub2\" {}\n",
	}
	for name, d := range diffs {
		t.Run(name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "change")
			if err := os.WriteFile(f, []byte(d), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := Affected(AffectedOptions{Head: writeTree(t, head), Diff: f, Limits: DefaultLimits})
			if err != nil {
				t.Fatal(err)
			}
			checkAffectedSchema(t, r)
			wantAffected(t, r, false, "", want...)
			if !slices.Equal(r.Changed, []string{"modules/sub/main.tf"}) {
				t.Errorf("changed = %q", r.Changed)
			}
		})
	}
	t.Run("a diff that does not fit is an error", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "change")
		if err := os.WriteFile(f, []byte(`[{"filename":"nope.tf","status":"modified","patch":"@@ -1 +1 @@\n-a\n+b"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Affected(AffectedOptions{Head: writeTree(t, head), Diff: f, Limits: DefaultLimits}); err == nil {
			t.Error("want an error")
		}
	})
	t.Run("base and diff together is an error", func(t *testing.T) {
		if _, err := Affected(AffectedOptions{Head: writeTree(t, head), Base: writeTree(t, head), Diff: "x", Limits: DefaultLimits}); err == nil {
			t.Error("want an error")
		}
	})
}

func TestInertDocPath(t *testing.T) {
	for p, want := range map[string]bool{
		"README.md": true, "modules/a/README.md": true, "docs/x.png": true, "docs/guide.rst": true,
		".github/workflows/ci.yml": true, "LICENSE": true, "CHANGELOG.md": true, ".gitignore": true,
		".pre-commit-config.yaml": true, ".editorconfig": true,
		"main.tf": false, "docs/example.tf": false, "x.tf.json": false, "terraform.tfvars": false,
		".terraform.lock.hcl": false, "tests/a.tftest.hcl": false, "policy.json": false, "examples/a/diagram.png": false,
		"scripts/run.sh": false, "templates/user_data.tpl": false,
	} {
		if got := InertDocPath(p); got != want {
			t.Errorf("InertDocPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// TestAffectedReadSiteCap treats a tree with more read sites than the cap as
// one that does not parse, so no docs change is inert there.
func TestAffectedReadSiteCap(t *testing.T) {
	t.Parallel()
	lim := DefaultLimits
	lim.maxReadSites = 1
	base := with(affectedHead, map[string]string{"main.tf": "locals {\n  a = \"x.json\"\n  b = \"y.json\"\n}\n"})
	head := with(base, map[string]string{"README.md": "# changed\n"})
	r, err := Affected(AffectedOptions{Head: writeTree(t, head), Base: writeTree(t, base), Limits: lim})
	if err != nil {
		t.Fatal(err)
	}
	checkAffectedSchema(t, r)
	wantAffected(t, r, false, FallbackUnparsed, "all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub")
}

// TestAffectedBackslashSource accepts a local source written with
// backslashes, as on Windows.
func TestAffectedBackslashSource(t *testing.T) {
	base := with(affectedHead, map[string]string{"examples/sub/main.tf": "module \"sub\" {\n  source = \"..\\\\..\\\\modules\\\\sub\"\n}\n"})
	head := with(base, map[string]string{"modules/sub/main.tf": "resource \"null_resource\" \"sub2\" {}\n"})
	wantAffected(t, runAffected(t, head, base), false, "", "caller examples/sub", "all examples/chain", "all examples/complete", "all examples/registry")
}

// TestAffectedModeChange: a change of the exec bit alone is a change, and
// never inert, whether the change is a base tree or a diff.
func TestAffectedModeChange(t *testing.T) {
	t.Parallel()
	all := []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"}
	chmod := func(t *testing.T, root, p string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(filepath.Join(root, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("base tree", func(t *testing.T) {
		head, base := writeTree(t, affectedHead), writeTree(t, affectedHead)
		chmod(t, head, "README.md", 0o755)
		r, err := Affected(AffectedOptions{Head: head, Base: base, Limits: DefaultLimits})
		if err != nil {
			t.Fatal(err)
		}
		wantAffected(t, r, false, "", all...)
		if !slices.Equal(r.Changed, []string{"README.md"}) {
			t.Errorf("changed = %q", r.Changed)
		}
		ht, bt := mustTree(t, head), mustTree(t, base)
		if !ht.Entries["README.md"].Executable() || bt.Entries["README.md"].Executable() || ht.Entries["README.md"].Same(bt.Entries["README.md"]) {
			t.Error("the exec bit is not read or not compared")
		}
		if ht.TreeSHA256() != bt.TreeSHA256() {
			t.Error("TreeSHA256 must not include the exec bit")
		}
	})
	diffs := map[string]string{
		"unified diff":             "diff --git a/README.md b/README.md\nold mode 100644\nnew mode 100755\n",
		"github list, no patch":    `[{"filename":"README.md","status":"modified","additions":0,"deletions":0}]`,
		"github list, changed":     `[{"filename":"README.md","status":"changed","additions":0,"deletions":0}]`,
		"github list, binary docs": `[{"filename":"docs/x.png","status":"modified","additions":0,"deletions":0}]`,
	}
	for name, d := range diffs {
		t.Run(name, func(t *testing.T) {
			head := writeTree(t, with(affectedHead, map[string]string{"docs/x.png": "\x00PNG"}))
			chmod(t, head, "README.md", 0o755)
			f := filepath.Join(t.TempDir(), "change")
			if err := os.WriteFile(f, []byte(d), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := Affected(AffectedOptions{Head: head, Diff: f, Limits: DefaultLimits})
			if err != nil {
				t.Fatal(err)
			}
			checkAffectedSchema(t, r)
			wantAffected(t, r, false, "", all...)
			if len(r.Changed) != 1 {
				t.Errorf("changed = %q", r.Changed)
			}
		})
	}
	t.Run("unified diff rebuilds the base mode", func(t *testing.T) {
		head := writeTree(t, affectedHead)
		chmod(t, head, "README.md", 0o755)
		ht := mustTree(t, head)
		f := filepath.Join(t.TempDir(), "change")
		if err := os.WriteFile(f, []byte("diff --git a/README.md b/README.md\nold mode 100644\nnew mode 100755\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		base, _, err := ReadDiffBase(ht, f, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		if b := base.Entries["README.md"]; b == nil || b.Kind != KindFile || b.Executable() || b.SHA256 != ht.Entries["README.md"].SHA256 {
			t.Errorf("base entry %+v", b)
		}
		if !base.Entries["main.tf"].Same(ht.Entries["main.tf"]) {
			t.Error("an unchanged file differs")
		}
	})
}

// TestAffectedOversize: a file over MaxFileBytes the diff does not list is
// unchanged, its base being the head's own entry; one the diff lists is
// changed and never inert.
func TestAffectedOversize(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", int(DefaultLimits.MaxFileBytes)+1)
	head := writeTree(t, with(affectedHead, map[string]string{
		"README.md": "# changed\n", "examples/complete/backup.zip": big, "docs/big.md": big,
	}))
	all := []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"}
	for name, tc := range map[string]struct {
		diff    string
		inert   bool
		changed []string
	}{
		"unlisted, files list": {
			diff:  `[{"filename":"README.md","status":"modified","additions":1,"deletions":1,"patch":"@@ -1 +1 @@\n-# module\n+# changed"}]`,
			inert: true, changed: []string{"README.md"},
		},
		"unlisted, unified diff": {
			diff:  "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-# module\n+# changed\n",
			inert: true, changed: []string{"README.md"},
		},
		"listed with no patch": {
			diff:    `[{"filename":"docs/big.md","status":"modified","additions":5,"deletions":1}]`,
			changed: []string{"docs/big.md"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "change")
			if err := os.WriteFile(f, []byte(tc.diff), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := Affected(AffectedOptions{Head: head, Diff: f, Limits: DefaultLimits})
			if err != nil {
				t.Fatal(err)
			}
			wantAffected(t, r, tc.inert, "", all...)
			if !slices.Equal(r.Changed, tc.changed) {
				t.Errorf("changed = %q, want %q", r.Changed, tc.changed)
			}
		})
	}
	t.Run("base tree: an identical oversize file is unchanged", func(t *testing.T) {
		base := writeTree(t, with(affectedHead, map[string]string{"examples/complete/backup.zip": big}))
		r := runAffectedDirs(t, writeTree(t, with(affectedHead, map[string]string{"examples/complete/backup.zip": big})), base)
		if len(r.Changed) != 0 {
			t.Errorf("changed = %q", r.Changed)
		}
	})
	t.Run("base tree: a changed oversize file is changed", func(t *testing.T) {
		base := writeTree(t, with(affectedHead, map[string]string{"examples/complete/backup.zip": big + "1"}))
		r := runAffectedDirs(t, writeTree(t, with(affectedHead, map[string]string{"examples/complete/backup.zip": big + "2"})), base)
		if !slices.Equal(r.Changed, []string{"examples/complete/backup.zip"}) || r.Inert {
			t.Errorf("changed = %q, inert %v", r.Changed, r.Inert)
		}
	})
}

func runAffectedDirs(t *testing.T, head, base string) *AffectedReport {
	t.Helper()
	r, err := Affected(AffectedOptions{Head: head, Base: base, Limits: DefaultLimits})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestAffectedDotTerraform: a committed .terraform directory is repository
// content whatever files sit in it. Terraform loads a local module source
// from it, so no marker file may hide a change there.
func TestAffectedDotTerraform(t *testing.T) {
	t.Parallel()
	const mod = "resource \"null_resource\" \"m\" {}\n"
	const mod2 = "resource \"null_resource\" \"m2\" {}\n"
	markers := map[string]string{
		".terraform/terraform.tfstate":     "{}",
		".terraform/modules/modules.json":  "{}",
		".terraform/providers/x/terraform": "bin",
		".terraform/environment":           "default",
		".terraform/plugin_path":           "x",
	}
	base := with(affectedHead, map[string]string{
		".terraform/m/main.tf":   mod,
		"examples/dot/main.tf":   "module \"m\" {\n  source = \"../../.terraform/m\"\n}\n",
		"examples/dot/README.md": "# dot\n",
	})
	maps.Copy(base, markers)
	all := []string{"all examples/chain", "all examples/complete", "all examples/registry", "all examples/sub"}
	callers := append([]string{"caller examples/dot"}, all...)

	patch := func(_ *testing.T, path, oldS, newS string) ghFile {
		return ghFile{Filename: path, Status: "modified", Additions: 1, Deletions: 1,
			Patch: new("@@ -1 +1 @@\n-" + strings.TrimSuffix(oldS, "\n") + "\n+" + strings.TrimSuffix(newS, "\n"))}
	}
	viaDiff := func(t *testing.T, head map[string]string, files ...ghFile) *AffectedReport {
		t.Helper()
		f := filepath.Join(t.TempDir(), "change")
		if err := os.WriteFile(f, []byte(ghList(t, files...)), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := Affected(AffectedOptions{Head: writeTree(t, head), Diff: f, Limits: DefaultLimits})
		if err != nil {
			t.Fatal(err)
		}
		checkAffectedSchema(t, r)
		return r
	}
	wantChanged := func(t *testing.T, r *AffectedReport, want ...string) {
		t.Helper()
		if !slices.Equal(r.Changed, want) {
			t.Errorf("changed = %q, want %q", r.Changed, want)
		}
	}

	t.Run("base: a module edit beside committed marker files selects its caller", func(t *testing.T) {
		r := runAffected(t, with(base, map[string]string{".terraform/m/main.tf": mod2}), base)
		wantAffected(t, r, false, "", callers...)
		wantChanged(t, r, ".terraform/m/main.tf")
	})
	t.Run("diff: the same change", func(t *testing.T) {
		head := with(base, map[string]string{".terraform/m/main.tf": mod2})
		r := viaDiff(t, head, patch(t, ".terraform/m/main.tf", mod, mod2))
		wantAffected(t, r, false, "", callers...)
		wantChanged(t, r, ".terraform/m/main.tf")
	})
	t.Run("diff: markers added by the same change hide nothing", func(t *testing.T) {
		head := with(base, map[string]string{".terraform/m/main.tf": mod2})
		files := []ghFile{patch(t, ".terraform/m/main.tf", mod, mod2)}
		for _, p := range slices.Sorted(maps.Keys(markers)) {
			files = append(files, ghFile{Filename: p, Status: "added"})
		}
		r := viaDiff(t, head, files...)
		wantAffected(t, r, false, "", callers...)
		if !slices.Contains(r.Changed, ".terraform/m/main.tf") {
			t.Errorf("changed = %q, want the module edit among them", r.Changed)
		}
	})
	t.Run("base: markers added by the same change hide nothing", func(t *testing.T) {
		without := maps.Clone(base)
		for p := range markers {
			delete(without, p)
		}
		r := runAffected(t, with(base, map[string]string{".terraform/m/main.tf": mod2}), without)
		wantAffected(t, r, false, "", callers...)
		if !slices.Contains(r.Changed, ".terraform/m/main.tf") {
			t.Errorf("changed = %q, want the module edit among them", r.Changed)
		}
	})
	t.Run("a .terraform file nothing reads is a change of no module, not inert", func(t *testing.T) {
		unused := with(affectedHead, map[string]string{".terraform/other/notes.txt": "a\n"})
		r := runAffected(t, with(unused, map[string]string{".terraform/other/notes.txt": "b\n"}), unused)
		wantAffected(t, r, false, "", all...)
		wantChanged(t, r, ".terraform/other/notes.txt")
		r = viaDiff(t, with(unused, map[string]string{".terraform/other/notes.txt": "b\n"}), patch(t, ".terraform/other/notes.txt", "a\n", "b\n"))
		wantAffected(t, r, false, "", all...)
		wantChanged(t, r, ".terraform/other/notes.txt")
	})
	t.Run("a sibling name is no .terraform", func(t *testing.T) {
		b := with(affectedHead, map[string]string{".terraform-x/y.txt": "a\n"})
		r := runAffected(t, with(b, map[string]string{".terraform-x/y.txt": "b\n"}), b)
		wantChanged(t, r, ".terraform-x/y.txt")
	})
}
