package behaviour

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modulestf/facts/internal/facts"
)

// TestReadForms holds what the read-site scan makes of each form of a read of
// an edited file. A result has one letter per check, i for inert and c for a
// change: a description edited in notes.tf and a line edited in notes.md, both
// by behaviour, then the same line by affected. before is the result of
// v0.23.1: no form may turn from a change to inert. A form that is inert here
// although the file may be read is a read the scan does not follow.
func TestReadForms(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		expr        string            // the value of an output; @ is the edited file
		extra       map[string]string // more files, "->" marks a link
		file        string            // the edited file without its extension, notes when empty
		before, now string
	}{
		"nothing reads it":                    {expr: `"a"`, before: "iii", now: "iii"},
		"a literal path":                      {expr: `file("@")`, before: "ccc", now: "ccc"},
		"a path from the module":              {expr: `file("${path.module}/@")`, before: "ccc", now: "ccc"},
		"a plain string":                      {expr: `"@"`, before: "ccc", now: "ccc"},
		"a string from the module":            {expr: `"${path.module}/@"`, before: "ccc", now: "ccc"},
		"a variable path":                     {expr: `file(var.p)`, before: "ccc", now: "ccc"},
		"a dynamic name":                      {expr: `file("${path.module}/${var.p}")`, before: "ccc", now: "ccc"},
		"a dynamic name with an extension":    {expr: `file("${path.module}/${var.p}.json")`, before: "ccc", now: "ccc"},
		"a path that leaves the tree":         {expr: `file("../${var.p}")`, before: "ccc", now: "ccc"},
		"a climbing suffix":                   {expr: `file("${path.module}/docs/${var.p}")`, before: "iii", now: "iii"},
		"a climbing name part":                {expr: `file("${path.module}/docs/a-${var.p}")`, before: "iii", now: "iii"},
		"a climbing string":                   {expr: `"docs/${var.p}"`, before: "iii", now: "iii"},
		"a literal climb":                     {expr: `file("${path.module}/docs/../@")`, before: "ccc", now: "ccc"},
		"no separator after the module":       {expr: `file("${path.module}notes.md")`, file: ".notes", before: "cii", now: "cii"},
		"no separator, in parentheses":        {expr: `file(("${path.module}notes.md"))`, file: ".notes", before: "ccc", now: "ccc"},
		"a path in parentheses":               {expr: `file(("${path.module}/@"))`, before: "ccc", now: "ccc"},
		"a dynamic path in parentheses":       {expr: `file(("docs/${var.p}"))`, before: "ccc", now: "ccc"},
		"a template in a template":            {expr: `file("${"docs/${var.p}"}")`, before: "iii", now: "iii"},
		"a joined path":                       {expr: `file(join("/", [path.module, "@"]))`, before: "ccc", now: "ccc"},
		"a formatted path":                    {expr: `file(format("%s/@", path.module))`, before: "ccc", now: "ccc"},
		"core:: with a variable":              {expr: `core::file(var.p)`, before: "iii", now: "ccc"},
		"core:: with a literal":               {expr: `core::file("@")`, before: "ccc", now: "ccc"},
		"core:: that reads nothing":           {expr: `core::upper(var.p)`, before: "iii", now: "iii"},
		"core:: with a string it drops":       {expr: `core::replace(var.p, "@", "")`, before: "ccc", now: "ccc"},
		"a string a function drops":           {expr: `replace(var.p, "@", "")`, before: "iii", now: "iii"},
		"a template that reads it":            {expr: `templatefile("${path.module}/t.tpl", {})`, extra: map[string]string{"t.tpl": `${file("@")}`}, before: "ccc", now: "ccc"},
		"a template that reads it by core::":  {expr: `templatefile("${path.module}/t.tpl", {})`, extra: map[string]string{"t.tpl": `${core::file("@")}`}, before: "iii", now: "ccc"},
		"a template by core::":                {expr: `core::templatefile("${path.module}/t.tpl", {})`, extra: map[string]string{"t.tpl": `${file("@")}`}, before: "iii", now: "ccc"},
		"a template with a variable path":     {expr: `templatefile("${path.module}/t.tpl", {})`, extra: map[string]string{"t.tpl": `${file(p)}`}, before: "ccc", now: "ccc"},
		"a template by a dynamic name":        {expr: `templatefile("${path.module}/docs/${var.p}.tpl", {})`, extra: map[string]string{"docs/t.tpl": `${file("@")}`}, before: "ccc", now: "ccc"},
		"a template that may leave the tree":  {expr: `templatefile("../${var.p}.tpl", {})`, before: "ccc", now: "ccc"},
		"a template that may climb":           {expr: `templatefile("${path.module}/docs/${var.p}.tpl", {})`, before: "iii", now: "iii"},
		"a climbing template in parentheses":  {expr: `templatefile(("${path.module}/docs/${var.p}.tpl"), {})`, before: "ccc", now: "ccc"},
		"a template string":                   {expr: `templatestring(var.p, {})`, before: "iii", now: "iii"},
		"a provider's function":               {expr: `provider::x::read("a")`, before: "iii", now: "iii"},
		"a link to it":                        {expr: `file("${path.module}/alias.txt")`, extra: map[string]string{"alias.txt": `->@`}, before: "iii", now: "ccc"},
		"a link in another letter case":       {expr: `file("ALIAS.txt")`, extra: map[string]string{"alias.txt": `->@`}, before: "iii", now: "ccc"},
		"a linked directory":                  {expr: `file("${path.module}/up/@")`, extra: map[string]string{"up": `->.`}, before: "iii", now: "ccc"},
		"a link nothing reads":                {expr: `file("${path.module}/docs/x.txt")`, extra: map[string]string{"alias.txt": `->@`}, before: "iii", now: "iii"},
		"another letter case":                 {expr: `file("${path.module}/@@")`, before: "iii", now: "ccc"},
		"a backslash path":                    {expr: `file("docs\\..\\@")`, before: "iii", now: "iii"},
		"a fileset of the module":             {expr: `fileset(path.module, "*")`, before: "ccc", now: "ccc"},
		"a fileset of another directory":      {expr: `fileset("${path.module}/docs", "*.txt")`, before: "iii", now: "iii"},
		"a fileset with a dynamic pattern":    {expr: `fileset("${path.module}/docs", var.p)`, before: "iii", now: "iii"},
		"a fileset with a wildcard directory": {expr: `fileset("${path.module}/d*", "*")`, before: "iii", now: "iii"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got strings.Builder
			check := func(ext string, run func(base, head string) bool) {
				file := c.file
				if file == "" {
					file = "notes"
				}
				file += ext
				tree := func(text string) string {
					m := maps.Clone(c.extra)
					if m == nil {
						m = map[string]string{}
					}
					for p, body := range m {
						m[p] = strings.ReplaceAll(body, "@", file)
					}
					m["docs/x.txt"], m["examples/a/main.tf"] = "x", "module \"a\" {\n  source = \"../..\"\n}\n"
					m["o.tf"] = "variable \"p\" {\n  type = string\n}\noutput \"o\" {\n  value = " +
						strings.NewReplacer("@@", strings.ToUpper(file), "@", file).Replace(c.expr) + "\n}\n"
					m[file] = "variable \"d\" {\n  description = \"" + text + "\"\n}\n"
					return writeLinkTree(t, m)
				}
				if run(tree("a"), tree("b")) {
					got.WriteByte('i')
				} else {
					got.WriteByte('c')
				}
			}
			behaviour := func(base, head string) bool {
				r, err := Run(Options{Head: head, Base: base, Limits: facts.DefaultLimits})
				if err != nil {
					t.Fatal(err)
				}
				return r.Inert
			}
			check(".tf", behaviour)
			check(".md", behaviour)
			check(".md", func(base, head string) bool {
				r, err := facts.Affected(facts.AffectedOptions{Head: head, Base: base, Limits: facts.DefaultLimits})
				if err != nil {
					t.Fatal(err)
				}
				return r.Inert
			})
			if got.String() != c.now {
				t.Errorf("got %s, want %s", got.String(), c.now)
			}
			for i := range c.before {
				if c.before[i] == 'c' && got.String()[i] != 'c' {
					t.Errorf("check %d: inert, and a change before", i+1)
				}
			}
		})
	}
}

// writeLinkTree writes a tree whose bodies that start with "->" are links.
func writeLinkTree(t *testing.T, files map[string]string) string {
	t.Helper()
	plain := map[string]string{}
	for p, body := range files {
		if !strings.HasPrefix(body, "->") {
			plain[p] = body
		}
	}
	root := writeTree(t, plain)
	for p, body := range files {
		if to, ok := strings.CutPrefix(body, "->"); ok {
			if err := os.Symlink(to, filepath.Join(root, p)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}
