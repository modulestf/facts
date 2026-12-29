package behaviour

import (
	"cmp"
	"maps"
	"slices"
	"testing"
)

// A .tf file read as data keeps a trigger for its bytes beside the trigger
// of its expressions, which decides only what those evaluate to.
func TestReadTFBesideExpression(t *testing.T) {
	t.Parallel()
	mod := func(read, v string) map[string]string {
		return map[string]string{"variables.tf": varX, "a.tf": "output \"o\" {\n  value = " + v + "\n}\n", "hash.tf": read}
	}
	for name, tc := range map[string]struct {
		file, read string
		want       bool
	}{
		"a digest of the file":           {"", "locals {\n  h = filesha256(\"${path.module}/a.tf\")\n}\n", true},
		"a digest at a computed path":    {"", "locals {\n  h = filesha256(var.x)\n}\n", true},
		"a digest of every file":         {"", "locals {\n  h = [for f in fileset(path.module, \"*.tf\") : filesha256(f)]\n}\n", true},
		"the names of the files":         {"", "locals {\n  h = fileset(var.x, \"*.tf\")\n}\n", false},
		"whether the file is there":      {"", "locals {\n  h = fileexists(\"${path.module}/a.tf\")\n}\n", false},
		"an archive of the directory":    {"", "data \"archive_file\" \"z\" {\n  source_dir = path.module\n}\n", true},
		"the file by its path":           {"", "resource \"aws_s3_object\" \"o\" {\n  source = \"${path.module}/a.tf\"\n}\n", true},
		"the directory to a module":      {"", "module \"m\" {\n  source = \"example/m/aws\"\n  dir    = \".\"\n}\n", true},
		"a template of the directory":    {"", "locals {\n  h = templatefile(\"${path.module}/${var.x}\", {})\n}\n", true},
		"the root from an example":       {"examples/a/main.tf", "module \"m\" {\n  source = \"example/m/aws\"\n  dir    = \"../..\"\n}\n", true},
		"a scan with a JSON file":        {"b.tf.json", "{}", true},
		"a digest in the core namespace": {"", "locals {\n  h = core::filesha256(join(\"\", [\"a\", \".tf\"]))\n}\n", true},
		"names under the directory":      {"", "locals {\n  h = fileset(\"${path.module}/\", \"*.tf\")\n}\n", false},
		"a digest of another file":       {"", "locals {\n  h = filesha256(\"${path.module}/variables.tf\")\n}\n", false},
		"a command":                      {"", "resource \"null_resource\" \"r\" {\n  provisioner \"local-exec\" {\n    command = \"echo a\"\n  }\n}\n", false},
		"a template at a computed path":  {"", "locals {\n  h = templatefile(var.x, {})\n}\n", false},
		"a prefix of slashes":            {"", "resource \"aws_x\" \"r\" {\n  prefix = \"/\"\n}\n", false},
		"a path in part":                 {"", "resource \"aws_x\" \"r\" {\n  source = \"${path.module}/${var.x}\"\n}\n", false},
		"a sibling of an example":        {"examples/a/main.tf", "module \"m\" {\n  source = \"example/m/aws\"\n  dir    = \"${path.cwd}/../fixtures\"\n}\n", false},
	} {
		base, head := mod("", `[var.x]`), mod("", `[(var.x)]`)
		file := cmp.Or(tc.file, "hash.tf")
		base[file], head[file] = tc.read, tc.read
		r := runPair(t, base, head, "")
		cats := categories(r)
		if !slices.Contains(cats, CatLocalsOutputs) || slices.Contains(cats, CatNonHCL) != tc.want {
			t.Errorf("%s: categories %v, want the bytes %v", name, cats, tc.want)
		}
	}
}

// Which sites take the bytes of a file with a trigger for its expressions.
func TestTakesBytes(t *testing.T) {
	t.Parallel()
	mod := func(arg string) string {
		return "module \"m\" {\n  source = \"example/m/aws\"\n  dir    = " + arg + "\n}\n"
	}
	for name, tc := range map[string]struct {
		reader, text, file string
		want               bool
	}{
		"the module directory":             {"main.tf", mod(`path.module`), "a.tf", true},
		"the module directory and a slash": {"main.tf", mod(`"${path.module}/"`), "a.tf", true},
		"the root directory and a slash":   {"main.tf", mod(`"${path.root}/"`), "a.tf", true},
		"a name in part":                   {"main.tf", mod(`"${path.module}/a${var.x}"`), "a.tf", false},
		"the root's path in an example":    {"main.tf", mod(`"a.tf"`), "examples/e/a.tf", true},
		"a submodule's path at the root":   {"modules/m/main.tf", mod(`"a.tf"`), "a.tf", true},
		"an example's path elsewhere":      {"examples/e/main.tf", mod(`"a.tf"`), "a.tf", false},
	} {
		tree := func(v string) map[string]string {
			return map[string]string{tc.reader: tc.text, "examples/e/x.tf": "", tc.file: varX + "output \"o\" {\n  value = " + v + "\n}\n"}
		}
		if cats := categories(runPair(t, tree(`[var.x]`), tree(`[(var.x)]`), "")); slices.Contains(cats, CatNonHCL) != tc.want {
			t.Errorf("%s: categories %v, want the bytes %v", name, cats, tc.want)
		}
	}
}

// The bytes of a file join every trigger that a plan or the sweep may
// decide, and none that is never verified.
func TestReadTFBesideOther(t *testing.T) {
	t.Parallel()
	digest := func(p string) string { return "locals {\n  h = filesha256(\"${path.module}/" + p + "\")\n}\n" }
	res := func(name, arg string) string {
		return "resource \"aws_s3_bucket\" \"" + name + "\" {\n  bucket = " + arg + "\n}\n"
	}
	for name, tc := range map[string]struct {
		base, head map[string]string
		want       bool
	}{
		"an argument":     {map[string]string{"a.tf": res("b", `[var.x]`)}, map[string]string{"a.tf": res("b", `local.h`)}, true},
		"a literal":       {map[string]string{"a.tf": res("b", `"p"`)}, map[string]string{"a.tf": res("b", `"q"`)}, true},
		"a moved address": {map[string]string{"a.tf": res("b", `"p"`)}, map[string]string{"a.tf": res("c", `"p"`)}, false},
		"an override":     {map[string]string{"a.tf": res("b", `"p"`), "override.tf": ""}, map[string]string{"a.tf": res("b", `"q"`), "override.tf": ""}, false},
		"a new directory": {map[string]string{"a.tf": res("b", `"p"`)}, map[string]string{"sub/a.tf": res("b", `"p"`)}, true},
	} {
		tc.base["hash.tf"], tc.head["hash.tf"] = digest("a.tf"), digest("a.tf")
		if cats := categories(runPair(t, tc.base, tc.head, "")); slices.Contains(cats, CatNonHCL) != tc.want {
			t.Errorf("%s: categories %v, want the bytes %v", name, cats, tc.want)
		}
	}
}

// A digest through a link may be one of any file.
func TestTakesBytesLink(t *testing.T) {
	t.Parallel()
	mod := func(read, v string) map[string]string {
		return map[string]string{"a.tf": varX + "output \"o\" {\n  value = " + v + "\n}\n", "hash.tf": "locals {\n  h = filesha256(\"${path.module}/" + read + "\")\n}\n",
			"b.txt": "b", "link": "->a.tf", "dir": "->modules", "modules/x.txt": ""}
	}
	for read, want := range map[string]bool{"link": true, "dir/x.txt": true, "b.txt": false} {
		if cats := categories(runPairLinks(t, mod(read, `[var.x]`), mod(read, `[(var.x)]`))); slices.Contains(cats, CatNonHCL) != want {
			t.Errorf("%s: categories %v, want the bytes %v", read, cats, want)
		}
	}
	base := mod("link", `[var.x]`)
	delete(base, "link")
	if cats := categories(runPairLinks(t, base, mod("link", `[(var.x)]`))); !slices.Contains(cats, CatNonHCL) {
		t.Errorf("a link at the head only: %v", cats)
	}
}

// A file the change adds is one more name for fileset.
func TestReadTFAddedName(t *testing.T) {
	t.Parallel()
	names := "locals {\n  h = fileset(var.x, \"*.tf\")\n}\n"
	base := map[string]string{"variables.tf": varX, "hash.tf": names}
	head := map[string]string{"variables.tf": varX, "hash.tf": names, "a.tf": "output \"o\" {\n  value = var.x\n}\n"}
	if cats := categories(runPair(t, base, head, "")); !slices.Contains(cats, CatLocalsOutputs) || !slices.Contains(cats, CatNonHCL) {
		t.Errorf("categories %v", cats)
	}
}

// A directory handed whole to code the tree does not hold may be read by it,
// so documentation under it is not inert. A dot that only separates or is
// compared, and the name of a directory, read nothing.
func TestInertDirectoryHandedWhole(t *testing.T) {
	t.Parallel()
	call := func(arg string) string {
		return "module \"m\" {\n  source = \"example/m/aws\"\n  dir    = " + arg + "\n}\n"
	}
	for name, tc := range map[string]struct {
		main  string
		inert bool
	}{
		"dot to a module":               {call(`"."`), false},
		"dot slash to a module":         {call(`"./"`), false},
		"dot dot to a module":           {call(`".."`), false},
		"dot in a list":                 {call(`[{ path = "." }]`), false},
		"dot by a variable":             {"variable \"d\" {\n  default = \".\"\n}\n" + call(`var.d`), false},
		"dot as a fallback":             {"variable \"d\" {\n  type = string\n}\n" + call(`coalesce(var.d, ".")`), false},
		"path.module to a module":       {call(`path.module`), false},
		"path.root to a module":         {call(`path.root`), false},
		"path.module by a function":     {call(`abspath(path.module)`), false},
		"dot to a provider argument":    {"resource \"docker_image\" \"i\" {\n  name = \"n\"\n  build {\n    context = \".\"\n  }\n}\n", false},
		"path.module to a provider":     {"resource \"docker_image\" \"i\" {\n  name = \"n\"\n  build {\n    context = path.module\n  }\n}\n", false},
		"a dot that joins":              {call(`join(".", ["a", var.x])`), true},
		"a dot that is replaced":        {call(`replace(var.x, ".", "-")`), true},
		"a dot that replaces":           {call(`replace(var.x, "-", ".")`), true},
		"a dot that is compared":        {call(`var.x == "." ? "a" : "b"`), true},
		"a dot in a template":           {call(`"${var.x}.b"`), true},
		"an empty string":               {call(`""`), true},
		"the name of the directory":     {call(`"ex-${basename(path.cwd)}"`), true},
		"another directory of the tree": {call(`"${path.module}/src"`), true},
	} {
		files := func(readme string) map[string]string {
			out := map[string]string{"main.tf": tc.main + varX}
			maps.Copy(out, map[string]string{"README.md": readme})
			return out
		}
		if r := runPair(t, files("a\n"), files("b\n"), ""); r.Inert != tc.inert {
			t.Errorf("%s: inert %v, want %v", name, r.Inert, tc.inert)
		}
	}
}
