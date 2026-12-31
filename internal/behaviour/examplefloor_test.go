package behaviour

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/facts"
	"github.com/modulestf/facts/internal/schematest"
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
		{name: "JSON in a directory with no native configuration", headEdits: map[string]string{"elsewhere/main.tf.json": "{}\n"}},
		{name: "OpenTofu in a directory with no native configuration", headEdits: map[string]string{"elsewhere/main.tofu": "locals {}\n"}},
		{name: "OpenTofu JSON in a directory with no native configuration", headEdits: map[string]string{"elsewhere/main.tofu.json": "{}\n"}},
		{name: "component JSON at head", headEdits: map[string]string{
			"main.tfcomponent.json": `{"component":{"demo":{"source":"./examples/demo"}}}`,
		}},
		{name: "stack JSON at base", baseEdits: map[string]string{
			"main.tfstack.json": `{"stack":{"demo":{"source":"./examples/demo"}}}`,
		}},
		{name: "deployment JSON at head", headEdits: map[string]string{
			"main.tfdeploy.json": `{"deployment":{"demo":{"source":"./examples/demo"}}}`,
		}},
		{name: "unrecognized Terraform JSON form", headEdits: map[string]string{"main.tffuture.json": "{}\n"}},
		{name: "JSON variables do not declare callers", headEdits: map[string]string{"main.tfvars.json": "{}\n"}, want: true},
		{name: "JSON test configuration", headEdits: map[string]string{"smoke.tftest.json": "{}\n"}},
		{name: "gitmodules at base", baseEdits: map[string]string{".gitmodules": "# submodule metadata\n"}},
		{name: "installed module cache", headEdits: map[string]string{"examples/demo/.terraform/modules/modules.json": "{}\n"}},
		{name: "dependency lock is not configuration", headEdits: map[string]string{"examples/demo/.terraform.lock.hcl": "# lock\n"}, want: true},
		{name: "linter configuration does not declare callers", headEdits: map[string]string{".tflint.hcl": "config {}\n"}, want: true},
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
			maps.Copy(base, tc.baseEdits)
			maps.Copy(head, tc.headEdits)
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

func TestExampleVersionFloorConfigNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file            string
		want, wantUpper bool
	}{
		{file: "helper.tf", want: true},
		{file: "input.tfvars", want: true, wantUpper: true},
		{file: "input.tfvars.json", want: true, wantUpper: true},
		{file: "input.tfvars.example", want: true, wantUpper: true},
		{file: "terraform.tfstate", want: true, wantUpper: true},
		{file: "terraform.tfstate.backup", want: true, wantUpper: true},
		{file: "user-data.tftpl", want: true, wantUpper: true},
		{file: "image.pkr.hcl", want: true, wantUpper: true},
		{file: ".terraform.lock.hcl", want: true, wantUpper: true},
		{file: ".tflint.hcl", want: true, wantUpper: true},
		{file: "README.md", want: true, wantUpper: true},
		{file: "override.tf"},
		{file: "custom_override.tf"},
		{file: ".hidden.tf"},
		{file: ".tf"},
		{file: ".tfcomponent.json"},
		{file: ".tfstack.json"},
		{file: ".tfdeploy.json"},
		{file: ".tftest.json"},
		{file: ".tofutest.json"},
		{file: ".tofumock.json"},
		{file: ".hcl"},
		{file: "main.tf.json"},
		{file: "main.tofu"},
		{file: "main.tofu.json"},
		{file: "example.tftest.hcl"},
		{file: "example.tftest.json"},
		{file: "example.tfmock.hcl"},
		{file: "example.tfmock.json"},
		{file: "example.tofutest.hcl"},
		{file: "example.tofutest.json"},
		{file: "example.tofumock.hcl"},
		{file: "example.tofumock.json"},
		{file: "main.tfcomponent.hcl"},
		{file: "main.tfcomponent.json"},
		{file: "main.tfstack.hcl"},
		{file: "main.tfstack.json"},
		{file: "main.tfdeploy.hcl"},
		{file: "main.tfdeploy.json"},
		{file: "terragrunt.hcl"},
		{file: "terragrunt.hcl.json"},
		{file: "config.hcl.backup"},
		{file: "input.tfvars.example.json"},
		{file: "terraform.tfstate.backup.json"},
		{file: "main.tffuture.json"},
		{file: ".gitmodules"},
	} {
		for _, variant := range []struct {
			file string
			want bool
		}{{tc.file, tc.want}, {strings.ToUpper(tc.file), tc.wantUpper}} {
			t.Run(variant.file, func(t *testing.T) {
				text := "locals {}\n"
				if strings.HasSuffix(strings.ToLower(variant.file), ".json") {
					text = `{"run":{"smoke":{"module":{"source":"./examples/demo"}}}}`
				}
				r, err := Run(floorOptions(t, map[string]string{floorFile: floorBase},
					map[string]string{floorFile: floorHead, variant.file: text}))
				if err != nil {
					t.Fatal(err)
				}
				assertExampleFloor(t, r, variant.want)
			})
		}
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
	t.Run("a gitlink at the base", func(t *testing.T) {
		o := floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: floorHead})
		if err := os.Mkdir(filepath.Join(o.Base, "gitlink"), 0o755); err != nil {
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
		before := `terraform { required_version = ">= 0.1, < 1.0" }` + "\n"
		unsatisfied := `terraform { required_version = ">= 2.0, < 1.0" }` + "\n"
		o := floorOptions(t, map[string]string{floorFile: before}, map[string]string{floorFile: unsatisfied})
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

func TestExampleVersionFloorMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, head string
		want             bool
	}{
		{name: "null head", base: `">= 1.8"`, head: "null"},
		{name: "lowered", base: `">= 1.8"`, head: `">= 0.12"`},
		{name: "upper bound changed", base: `"< 2.0"`, head: `"< 1.8"`},
		{name: "only an upper bound added", head: `"< 2.0"`},
		{name: "empty constraint added", head: `""`},
		{name: "existing floor unchanged", base: `">= 1.8, < 2.0"`, head: `">= 1.8, < 1.9"`},
		{name: "raise drops the only upper bound", base: `"< 1.6"`, head: `">= 0.0.1"`},
		{name: "raise loosens the upper bound", base: `">= 1.0, < 2.0"`, head: `">= 1.8, < 3.0"`},
		{name: "raise changes upper bound inclusivity", base: `">= 1.0, < 2.0"`, head: `">= 1.8, <= 2.0"`},
		{name: "raise adds an upper bound", base: `">= 1.0"`, head: `">= 1.8, < 2.0"`},
		{name: "raise changes a pessimistic bound", base: `"~> 1.0"`, head: `"~> 2.0"`},
		{name: "raise changes an exact version ceiling", base: `"1.0"`, head: `"= 1.8"`},
		{name: "raise drops an inclusive upper bound", base: `">= 1.0, <= 1.17"`, head: `">= 1.8"`},
		{name: "raise changes an exact pin", base: `"= 1.5.0"`, head: `"= 1.17.0"`},
		{name: "raise changes a bare version", base: `"1.5.0"`, head: `"1.17.0"`},
		{name: "raise keeps reordered upper bounds", base: `">= 1.0, < 2.0, <= 3.0"`, head: `"<=3.0, <2.0, >= 1.8"`, want: true},
		{name: "last lower bound raises the floor", base: `">= 1.0, < 2.0"`, head: `">= 1.0, >= 1.8, < 2.0"`, want: true},
		{name: "old floor is the highest lower bound", base: `">= 1.0, >= 1.8, < 2.0"`, head: `">= 1.0, >= 1.7, < 2.0"`},
		{name: "added readable floor", head: `">= 1.8, < 2.0"`, want: true},
		{name: "added explicit zero floor", head: `">= 0.0.0"`, want: true},
		{name: "unreadable head clause", base: `">= 1.0"`, head: `">= 1.8, != 1.8.2"`},
		{name: "unreadable base clause", base: `"> 1.0"`, head: `">= 1.8"`},
		{name: "null base is a written expression", base: "null", head: `">= 1.8"`},
		{name: "an oversized base expression is not an absent constraint", base: `"` + strings.Repeat("x", maxExprBytes) + `"`, head: `">= 1.8"`},
		{name: "interpolation is not literal", base: `">= 1.0"`, head: `"${">= 1.8"}"`},
		{name: "inlined local is not literal", base: `">= 1.0"`, head: `local.floor`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := func(expr string) string {
				const locals = "locals { floor = \">= 1.8\" }\n"
				if expr == "" {
					return locals + "terraform {}\n"
				}
				return locals + "terraform { required_version = " + expr + " }\n"
			}
			r, err := Run(floorOptions(t, map[string]string{floorFile: body(tc.base)}, map[string]string{floorFile: body(tc.head)}))
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Triggers) != 1 || r.Triggers[0].Category != CatVersionFloor {
				t.Fatalf("want one version floor trigger, got %+v", r.Triggers)
			}
			assertExampleFloor(t, r, tc.want)
		})
	}
}

func TestExampleVersionFloorFile(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"versions.tf", "modules/demo/versions.tf", "examples/demo/nested/versions.tf", "examples/demo!/versions.tf"} {
		t.Run(file, func(t *testing.T) {
			o := floorOptions(t, map[string]string{file: floorBase}, map[string]string{file: floorHead})
			r, err := Run(o)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Triggers) != 1 || r.Triggers[0].Category != CatVersionFloor {
				t.Fatalf("want one version floor trigger, got %+v", r.Triggers)
			}
			assertExampleFloor(t, r, false)
		})
	}
}

func TestReadBehaviourRefusesInvalidExampleFloorMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, head string
		inlined          bool
	}{
		{name: "not an example", file: "versions.tf", head: `">= 1.8"`},
		{name: "not a clean path", file: "examples/../versions.tf", head: `">= 1.8"`},
		{name: "Terraform ignores the file", file: "examples/demo/.versions.tf", head: `">= 1.8"`},
		{name: "override file", file: "examples/demo/override.tf", head: `">= 1.8"`},
		{name: "named override file", file: "examples/demo/custom_override.tf", head: `">= 1.8"`},
		{name: "not a raise", file: floorFile, head: `">= 0.12"`},
		{name: "inlined expression is not the literal source", file: floorFile, head: `">= 1.8"`, inlined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{SchemaVersion: SchemaVersion, Triggers: []Trigger{{
				ID: "T-001", File: tc.file, Category: CatVersionFloor, ChangeKind: KindModified,
				Attribute: new("required_version"), Address: new("terraform"), Levels: []string{LevelCompat},
				BaseExpr: new(`">= 1.0"`), HeadExpr: new(tc.head), Inlined: tc.inlined, ExampleVersionFloor: true,
			}}}
			doc, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ReadBehaviour(writeJSON(t, "behaviour.json", string(doc)))
			if err == nil || !strings.Contains(err.Error(), "not an example version floor") {
				t.Fatalf("ReadBehaviour error = %v, want invalid example floor", err)
			}
		})
	}
}

func TestExampleVersionFloorSchema(t *testing.T) {
	t.Parallel()
	schemas := schematest.Load(t, "../../schema")
	r, err := Run(floorOptions(t, map[string]string{floorFile: floorBase}, map[string]string{floorFile: floorHead}))
	if err != nil {
		t.Fatal(err)
	}
	assertExampleFloor(t, r, true)
	for _, tc := range []struct {
		name string
		edit func(*Trigger)
		want bool
	}{
		{name: "valid modified", want: true},
		{name: "valid added", edit: func(tr *Trigger) {
			tr.ChangeKind, tr.BaseExpr = KindAdded, nil
		}, want: true},
		{name: "removal", edit: func(tr *Trigger) { tr.ChangeKind = KindRemoved }},
		{name: "added with a base", edit: func(tr *Trigger) { tr.ChangeKind = KindAdded }},
		{name: "modified without a base", edit: func(tr *Trigger) { tr.BaseExpr = nil }},
		{name: "inlined", edit: func(tr *Trigger) { tr.Inlined = true }},
		{name: "parent directory", edit: func(tr *Trigger) { tr.File = "examples/../versions.tf" }},
		{name: "current directory", edit: func(tr *Trigger) { tr.File = "examples/./versions.tf" }},
		{name: "hidden file", edit: func(tr *Trigger) { tr.File = "examples/demo/.versions.tf" }},
		{name: "override file", edit: func(tr *Trigger) { tr.File = "examples/demo/override.tf" }},
		{name: "named override file", edit: func(tr *Trigger) { tr.File = "examples/demo/custom_override.tf" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := r.Triggers[0]
			if tc.edit != nil {
				tc.edit(&tr)
			}
			doc := *r
			doc.Triggers = []Trigger{tr}
			errs := schemas.Validate("behaviour.schema.json", schematest.DecodeJSON(t, mustJSON(t, doc)))
			if ok := len(errs) == 0; ok != tc.want {
				t.Errorf("schema acceptance = %v, want %v: %v", ok, tc.want, errs)
			}
		})
	}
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
