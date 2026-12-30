package behaviour

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/modulestf/facts/internal/facts"
)

var (
	exampleFloorFile = regexp.MustCompile(`^examples/[A-Za-z0-9._-]+/[^/]+\.tf$`)
	localFloorSource = regexp.MustCompile(`^\.{1,2}/[A-Za-z0-9._/-]*$`)
	// A registry address fetches a package outside this tree. Admit only
	// plain addresses and subdirectories without climbing or globbing.
	registryFloorSource = regexp.MustCompile(
		`^([A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+/)?[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+(//[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*)?$`,
	)
)

// exampleFloor reports the only trigger shape a successful example head
// plan can settle. A removal has no constraint for init to check.
func exampleFloor(t Trigger) bool {
	return t.Category == CatVersionFloor && len(t.AlsoCategories) == 0 &&
		deref(t.Attribute) == "required_version" && deref(t.Address) == "terraform" &&
		t.HeadExpr != nil && slices.Equal(t.Levels, []string{LevelCompat}) && exampleFloorFile.MatchString(t.File)
}

// markExampleFloors runs after trigger merging. Absence of an incoming local
// call has to hold at both revisions, including calls from the example itself
// or a directory nested under it.
func (c *classifier) markExampleFloors(triggers []Trigger) error {
	if !c.repositorySnapshots || !c.sites.complete || !slices.ContainsFunc(triggers, exampleFloor) {
		return nil
	}
	called := map[string]bool{}
	for _, tree := range []*facts.Tree{c.base, c.head} {
		ok, err := collectExampleCallTargets(tree, c.lim, called)
		if !ok || err != nil {
			return err
		}
	}
	for i, t := range triggers {
		if exampleFloor(t) && !called[strings.ToLower(path.Dir(t.File))] {
			triggers[i].ExampleVersionFloor = true
		}
	}
	return nil
}

// collectExampleCallTargets records local targets in a complete snapshot.
// Any configuration form or source we cannot resolve keeps the seal open.
func collectExampleCallTargets(t *facts.Tree, lim facts.Limits, called map[string]bool) (bool, error) {
	if t.HasGitlinks() {
		return false, nil
	}
	parsed := map[string]bool{}
	for _, p := range t.Paths {
		name, dir := path.Base(p), path.Dir(p)
		e := t.Entries[p]
		opaque := e.Kind != facts.KindFile && e.Kind != facts.KindOversize
		wrapper := name == ".gitmodules" || strings.HasSuffix(name, ".tftest.json") ||
			strings.HasSuffix(name, ".hcl") && name != ".terraform.lock.hcl"
		if opaque || wrapper || strings.Contains("/"+strings.ToLower(p), "/.terraform/") {
			return false, nil
		}
		if !isConfigName(p) || parsed[dir] {
			continue
		}
		parsed[dir] = true
		m, err := facts.ParseDir(t, dir, lim)
		if err != nil || len(m.Unsupported) != 0 {
			return false, err
		}
		for _, call := range m.ModuleCalls {
			if registryFloorSource.MatchString(call.Source) {
				continue
			}
			target := path.Join(dir, call.Source)
			local := localFloorSource.MatchString(call.Source) && !strings.Contains(call.Source, "//")
			if !local || target == ".." || strings.HasPrefix(target, "../") || !t.Dirs[target] {
				return false, nil
			}
			called[strings.ToLower(target)] = true
		}
	}
	return true, nil
}
