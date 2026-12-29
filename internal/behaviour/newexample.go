package behaviour

import (
	"bytes"
	"path"
	"slices"
	"strings"

	"github.com/modulestf/facts/internal/facts"
)

// reasonNewExample is the reason of each trigger of a new example
// directory.
const reasonNewExample = "a file of an example directory the change adds, which no other configuration file names: " +
	"it changes no behaviour of the module, and its own plan is the evidence it works"

// configLike reports a name a Terraform, OpenTofu, test or wrapper tool may
// load as configuration, so its text may call a module directory.
func configLike(name string) bool {
	for _, s := range []string{".tf", ".tf.json", ".tofu", ".tofu.json", ".hcl", ".tftest.json", ".tfvars", ".tfvars.json"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// newExample reports whether dir is an example directory the change adds
// that nothing else can call: it is sealed, no entry at or under it exists at
// the base, and every change under it adds a file.
func (c *classifier) newExample(dir string, changes []change) bool {
	under := func(p string) bool { return strings.HasPrefix(p, dir+"/") }
	for _, ch := range changes {
		if under(ch.path) && ch.kind != KindAdded {
			return false
		}
	}
	return !slices.ContainsFunc(c.base.Paths, under) && c.sealedExample(dir)
}

// sealedExample reports an example directory nothing else can call: it is
// under examples/, and no configuration file outside it, at either revision,
// holds its last path segment in any letter case, or a \u or \U escape that
// could spell it. Any link, submodule pointer or configuration file whose
// content is not read, in either tree, is a no, and so is any doubt.
func (c *classifier) sealedExample(dir string) bool {
	sealed, done := c.sealed[dir]
	if !done {
		sealed = strings.HasPrefix(dir, "examples/") && !c.hasLinks() && c.unnamed(dir)
		c.sealed[dir] = sealed
	}
	return sealed
}

// unnamed reports a directory whose last path segment no configuration file
// outside it holds: see sealedExample.
func (c *classifier) unnamed(dir string) bool {
	name := bytes.ToLower([]byte(path.Base(dir)))
	for _, t := range []*facts.Tree{c.base, c.head} {
		if t.HasGitlinks() {
			return false
		}
		for _, p := range t.Paths {
			e := t.Entries[p]
			if strings.HasPrefix(p, dir+"/") || !configLike(path.Base(p)) {
				continue
			}
			if e.Data == nil || bytes.Contains(bytes.ToLower(e.Data), name) || bytes.Contains(e.Data, []byte(`\u`)) || bytes.Contains(e.Data, []byte(`\U`)) {
				return false
			}
		}
	}
	return true
}

// newExampleSpecs returns one trigger per changed .tf file of a new
// example directory. It selects no level, so it stays unverifiable.
func newExampleSpecs(dir string, changes []change) []spec {
	var out []spec
	for _, ch := range changes {
		if isConfigName(ch.path) && path.Dir(ch.path) == dir {
			out = append(out, spec{file: ch.path, cat: CatUnclassified, kind: ch.kind, noLevels: true, reason: reasonNewExample})
		}
	}
	return out
}
