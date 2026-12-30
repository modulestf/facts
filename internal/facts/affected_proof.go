package facts

import (
	"path"
	"slices"
	"strings"
)

// proofInputs limits the proof to ordinary documentation and metadata
// changes between two snapshots. Every configuration byte is the same at
// both revisions, so the head read-site scan and call graph cover both.
func proofInputs(head, base *Tree, changed []string) bool {
	if len(changed) == 0 {
		return false
	}
	for _, p := range changed {
		h, b := head.Entries[p], base.Entries[p]
		if !InertDocPath(p) || dirLoaded(p, h, b) || modeChanged(h, b) || !plainProofPath(p) {
			return false
		}
		switch strings.ToLower(path.Base(p)) {
		case ".terraformrc", "terraform.rc", ".tofurc", "tofu.rc", ".gitmodules":
			return false
		}
	}
	for _, t := range []*Tree{head, base} {
		if t.HasGitlinks() || slices.ContainsFunc(t.Paths, func(p string) bool {
			e := t.Entries[p]
			name := strings.ToLower(path.Base(p))
			// State can bring in provider code without a resource block. The
			// scanner also does not model expressions in variable files.
			input := strings.HasSuffix(name, ".tfstate") || strings.HasSuffix(name, ".tfstate.backup") ||
				strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tfvars.json")
			return input || !inertEntry(e) || strings.Contains("/"+strings.ToLower(p), "/.terraform/")
		}) {
			return false
		}
	}
	return true
}

// opaqueModule reports a directory where code outside the scanned HCL may
// run. The rank can still use the known read sites. A plan waiver cannot
// assume that arbitrary provider or backend code performs no other reads.
func opaqueModule(m *Module) bool {
	return len(m.Providers) > 0 || len(m.Resources) > 0 || len(m.Removed) > 0 ||
		slices.ContainsFunc(m.Terraform, func(t Terraform) bool { return len(t.Body.Blocks) > 0 }) ||
		slices.ContainsFunc(m.Other, func(b OtherBlock) bool { return b.Type != "locals" })
}

// opaqueRead excludes paths whose resolved target the scanner does not
// constrain. A fileset pattern may walk beyond its first argument. A
// template may itself read another template, which is not scanned again.
func opaqueRead(s ReadSite) bool {
	return !s.Exact || s.Kind == "fileset" || s.Kind == "templatefile" ||
		!plainProofPath(s.Text) || strings.HasPrefix(s.Text, "~") || strings.HasPrefix(s.Text, "/")
}

// plainProofPath excludes paths requiring platform-specific interpretation.
func plainProofPath(p string) bool {
	return !strings.ContainsAny(p, ":\\") &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r > 0x7e })
}
