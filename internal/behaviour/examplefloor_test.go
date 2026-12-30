package behaviour

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/facts"
)

const (
	floorFile = "examples/demo/versions.tf"
	floorBase = "terraform { required_version = \">= 1.0\" }\n"
	floorHead = "terraform { required_version = \">= 1.8\" }\n"
)

func floorOptions(t *testing.T, before, after map[string]string) Options {
	t.Helper()
	return Options{
		Head: writeTree(t, after), Base: writeTree(t, before),
		RepositoryRoot: true, Limits: facts.DefaultLimits,
	}
}

func TestExampleVersionFloor(t *testing.T) {
	t.Parallel()
	module := func(source string) string { return "module \"callee\" { source = " + source + " }\n" }
	local := module(`"./examples/demo"`)
	remote := module(`"terraform-aws-modules/vpc/aws"`)
	const providerBase = "terraform {\n required_providers {\n  random = { source = \"hashicorp/random\", version = \">= 1.0\" }\n }\n}\n"
	tests := []struct {
		name      string
		baseEdits map[string]string
		headEdits map[string]string
		prefixed  bool
		want      bool
	}{
		{name: "local and registry dependencies of an uncalled example", want: true},
		{name: "a narrowed tree", prefixed: true},
		{name: "called at head", headEdits: map[string]string{"root-caller.tf": local}},
		{name: "called at base", baseEdits: map[string]string{"root-caller.tf": local}},
		{name: "called by another example", headEdits: map[string]string{"examples/other/main.tf": module(`"../demo"`)}},
		{name: "called by a nested configuration without spelling the example name",
			headEdits: map[string]string{"examples/demo/nested/main.tf": module(`"../"`)}},
		{name: "self-call without spelling the example name",
			headEdits: map[string]string{"examples/demo/self.tf": module(`"./"`)}},
		{name: "dynamic source", headEdits: map[string]string{"root-caller.tf": module("var.source")}},
		{name: "unknown package source", headEdits: map[string]string{"root-caller.tf": module(`"git::file:///repo"`)}},
		{name: "absolute source", headEdits: map[string]string{"root-caller.tf": module(`"/repo/examples/demo"`)}},
		{name: "source outside the repository", headEdits: map[string]string{"root-caller.tf": module(`"../other"`)}},
		{name: "override", headEdits: map[string]string{"root_override.tf": "locals {}\n"}},
		{name: "unparsed", headEdits: map[string]string{"elsewhere/main.tf": "locals {\n"}},
		{name: "JSON", headEdits: map[string]string{"root-caller.tf.json": "{}\n"}},
		{name: "OpenTofu", headEdits: map[string]string{"main.tofu": "locals {}\n"}},
		{name: "OpenTofu JSON", headEdits: map[string]string{"main.tofu.json": "{}\n"}},
		{name: "test configuration", headEdits: map[string]string{"smoke.tftest.hcl": "run \"smoke\" {}\n"}},
		{name: "wrapper configuration", headEdits: map[string]string{"terragrunt.hcl": "{}\n"}},
		{name: "a root floor and an example floor", baseEdits: map[string]string{"versions.tf": floorBase},
			headEdits: map[string]string{"versions.tf": floorHead}, want: true},
		{name: "provider constraint", baseEdits: map[string]string{floorFile: providerBase},
			headEdits: map[string]string{floorFile: strings.Replace(providerBase, "1.0", "1.8", 1)}},
		{name: "removed core floor", headEdits: map[string]string{floorFile: "terraform {}\n"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := map[string]string{"main.tf": "locals {}\n", floorFile: floorBase,
				"examples/demo/main.tf": remote + strings.Replace(module(`"../../"`), "callee", "root", 1)}
			head := map[string]string{"main.tf": base["main.tf"], floorFile: floorHead,
				"examples/demo/main.tf": base["examples/demo/main.tf"]}
			for p, content := range tc.baseEdits {
				base[p] = content
			}
			for p, content := range tc.headEdits {
				head[p] = content
			}
			o := floorOptions(t, base, head)
			o.RepositoryRoot = !tc.prefixed
			r, err := Run(o)
			if err != nil {
				t.Fatal(err)
			}
			assertExampleFloor(t, r, tc.want)
		})
	}
}

func TestExampleVersionFloorNeedsSeal(t *testing.T) {
	t.Parallel()
	t.Run("a link at the base", func(t *testing.T) {
		o := floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: floorHead})
		if err := os.Symlink("examples/demo", filepath.Join(o.Base, "alias")); err != nil {
			t.Fatal(err)
		}
		r, err := Run(o)
		if err != nil {
			t.Fatal(err)
		}
		assertExampleFloor(t, r, false)
	})
	t.Run("a diff cannot establish the seal", func(t *testing.T) {
		o := floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: floorHead})
		o.Base = ""
		o.Diff = filepath.Join(t.TempDir(), "files.json")
		files := []map[string]string{{"filename": floorFile, "status": "modified",
			"patch": "@@ -1 +1 @@\n-" + strings.TrimSuffix(floorBase, "\n") + "\n+" + floorHead}}
		doc, err := json.Marshal(files)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(o.Diff, doc, 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := Run(o)
		if err != nil {
			t.Fatal(err)
		}
		assertExampleFloor(t, r, false)
	})
	t.Run("the mark alone does not settle a floor", func(t *testing.T) {
		unsatisfied := "terraform { required_version = \"= 0.0.0\" }\n"
		o := floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: unsatisfied})
		r, err := Run(o)
		if err != nil {
			t.Fatal(err)
		}
		assertExampleFloor(t, r, true)
		l := &Ladder{Coverage: Coverage{Class: "complete", Examples: []CoverageExample{
			{Dir: "examples/demo", Head: "init-failed"},
		}}}
		state := evalTrigger(r.Triggers[0], l, nil, nil, map[string]bool{}, false)
		if state.State != StateUnverifiable {
			t.Fatalf("a floor with no head plan is %s, want unverifiable", state.State)
		}
	})
	t.Run("a category merged with the floor", func(t *testing.T) {
		o := floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: floorHead})
		r, err := Run(o)
		if err != nil {
			t.Fatal(err)
		}
		assertExampleFloor(t, r, true)
		tr := r.Triggers[0]
		tr.AlsoCategories = []string{CatLiteral}
		if exampleFloor(tr) {
			t.Fatal("a mixed category still qualifies")
		}
	})
}

func assertExampleFloor(t *testing.T, r *Report, want bool) {
	t.Helper()
	var found bool
	for _, tr := range r.Triggers {
		if tr.ExampleVersionFloor {
			if found || tr.File != floorFile || !exampleFloor(tr) {
				t.Fatalf("unexpected floor mark on %+v", tr)
			}
			found = true
		}
	}
	if found != want {
		t.Errorf("floor mark = %v, want %v, triggers: %+v", found, want, r.Triggers)
	}
}
