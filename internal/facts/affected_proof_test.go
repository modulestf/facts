package facts

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const reachExample = "examples/demo"

func TestAffectedOutOfReach(t *testing.T) {
	t.Parallel()
	const (
		demo = reachExample + "/main.tf"
		doc  = reachExample + "/README.md"
		leaf = "modules/leaf/main.tf"
		call = "module \"leaf\" {\n  source = \"../../modules/leaf\"\n}\n"
	)
	base := map[string]string{
		demo: call, leaf: "locals { name = \"leaf\" }\n", doc: "# Before\n",
		"examples/reader/main.tf": "locals { doc = file(\"../demo/README.md\") }\n",
	}
	cases := []struct {
		name     string
		extra    map[string]string // in both trees
		change   map[string]string // head only
		reason   string
		fallback string
		out      bool
	}{
		{name: "unread by this graph", reason: ReasonAll, out: true},
		{name: "file", extra: map[string]string{demo: "locals { doc = file(\"README.md\") }\n"}, reason: ReasonTouched},
		{name: "templatefile", extra: map[string]string{demo: "locals { doc = templatefile(\"README.md\", {}) }\n"}, reason: ReasonTouched},
		{name: "fileset", extra: map[string]string{demo: "locals { docs = fileset(path.root, \"*.md\") }\n"}, reason: ReasonTouched},
		{name: "filemd5", extra: map[string]string{demo: "locals { doc = filemd5(\"README.md\") }\n"}, reason: ReasonTouched},
		{name: "archive", extra: map[string]string{demo: "data \"archive_file\" \"doc\" {\n source_file = \"README.md\"\n}\n"}, reason: ReasonTouched},
		{name: "local-exec", extra: map[string]string{demo: "resource \"terraform_data\" \"x\" {\n provisioner \"local-exec\" {\n command = \"cat README.md\"\n }\n}\n"}, reason: ReasonTouched},
		{name: "provider function", extra: map[string]string{demo: "locals { doc = provider::example::read() }\n"}, reason: ReasonTouched},
		{name: "provider with unmodelled reads", extra: map[string]string{leaf: "data \"example_document\" \"doc\" {}\n"}, reason: ReasonAll},
		{name: "called module reads path.root", extra: map[string]string{leaf: "locals { doc = file(\"${path.root}/README.md\") }\n"}, reason: ReasonCaller},
		{name: "called module configuration changes", change: map[string]string{leaf: "locals { name = \"new\" }\n"}, reason: ReasonCaller},
		{name: "a loaded file can also be read across graphs", extra: map[string]string{demo: "locals { doc = file(\"../../other.tf\") }\n"}, change: map[string]string{"other.tf": "locals {}\n"}, reason: ReasonTouched},
		{name: "an unknown path suffix can leave its prefix", extra: map[string]string{demo: "locals { doc = file(\"dir/${var.name}\") }\n"}, reason: ReasonAll},
		{name: "outside module", extra: map[string]string{demo: "module \"outside\" { source = \"../../../external\" }\n"}, reason: ReasonAll},
		{name: "registry source in a called module", extra: map[string]string{leaf: "module \"remote\" { source = \"example/remote/aws\" }\n"}, reason: ReasonAll},
		{name: "missing local callee", extra: map[string]string{leaf: ""}, reason: ReasonAll},
		{name: "unparsed", extra: map[string]string{"elsewhere/main.tf": "locals {\n"}, reason: ReasonAll, fallback: FallbackUnparsed},
		{name: "dynamic source", extra: map[string]string{leaf: "module \"other\" { source = var.src }\n"}, reason: ReasonAll, fallback: FallbackDynamicSource},
		{name: "override", extra: map[string]string{reachExample + "/config_override.tf": "locals {}\n"}, reason: ReasonAll, fallback: FallbackUnparsed},
		{name: "JSON", extra: map[string]string{reachExample + "/config.tf.json": "{}\n"}, reason: ReasonAll, fallback: FallbackUnparsed},
		{name: "OpenTofu", extra: map[string]string{reachExample + "/main.tofu": "locals {}\n"}, reason: ReasonAll, fallback: FallbackUnparsed},
		{name: "OpenTofu JSON", extra: map[string]string{reachExample + "/main.tofu.json": "{}\n"}, reason: ReasonAll, fallback: FallbackUnparsed},
		{name: "CLI config under metadata", change: map[string]string{".github/.terraformrc": "disable_checkpoint = true\n"}, reason: ReasonAll},
		{name: "unchanged state can bring in provider code", extra: map[string]string{reachExample + "/terraform.tfstate": "{}\n"}, reason: ReasonAll},
		{name: "an unchanged variable file is opaque", extra: map[string]string{reachExample + "/terraform.tfvars": "doc = file(\"README.md\")\n"}, reason: ReasonAll},
		{name: "lock file", change: map[string]string{reachExample + "/.terraform.lock.hcl": "# new\n"}, reason: ReasonTouched},
		{name: "tfvars", change: map[string]string{reachExample + "/test.auto.tfvars": "x = 2\n"}, reason: ReasonTouched},
		{name: "JSON tfvars", change: map[string]string{reachExample + "/test.auto.tfvars.json": "{}\n"}, reason: ReasonTouched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := with(base, tc.extra)
			h := with(with(b, map[string]string{doc: "# After\n"}), tc.change)
			r := runAffected(t, h, b)
			assertReachExample(t, r, tc.reason, tc.fallback, tc.out)
			if tc.out && r.Inert {
				t.Fatal("the reader in a different example makes this change non-inert")
			}
		})
	}
}

func TestAffectedOutOfReachNeedsSnapshots(t *testing.T) {
	t.Parallel()
	files := map[string]string{reachExample + "/main.tf": "locals {}\n", reachExample + "/README.md": "# Before\n"}
	base := writeTree(t, files)
	head := writeTree(t, with(files, map[string]string{reachExample + "/README.md": "# After\n"}))
	o := AffectedOptions{Head: head, Limits: DefaultLimits}
	r, err := Affected(o)
	if err != nil {
		t.Fatal(err)
	}
	assertReachExample(t, r, ReasonAll, FallbackNoChangeInput, false)
	o.Diff = filepath.Join(t.TempDir(), "files.json")
	if err := os.WriteFile(o.Diff, []byte(`[{"filename":"examples/demo/README.md","status":"modified"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = Affected(o)
	if err != nil {
		t.Fatal(err)
	}
	assertReachExample(t, r, ReasonAll, "", false)

	o.Base, o.Diff = base, ""
	// An unchanged alias can let a read reach a changed file by another
	// path. Its absence from Changed does not close the graph.
	for _, tree := range []string{base, head} {
		if err := os.Symlink(reachExample, filepath.Join(tree, "alias")); err != nil {
			t.Fatal(err)
		}
	}
	r, err = Affected(o)
	if err != nil {
		t.Fatal(err)
	}
	assertReachExample(t, r, ReasonAll, "", false)
}

func assertReachExample(t *testing.T, r *AffectedReport, reason, fallback string, out bool) {
	t.Helper()
	i := slices.IndexFunc(r.Examples, func(e AffectedExample) bool { return e.Dir == reachExample })
	want := AffectedExample{Dir: reachExample, Reason: reason, OutOfReach: out}
	if i == -1 || r.Examples[i] != want {
		t.Errorf("examples = %+v, want %+v", r.Examples, want)
	}
	if got := r.Fallback; got == nil && fallback != "" || got != nil && *got != fallback {
		t.Errorf("fallback = %v, want %q", got, fallback)
	}
}
