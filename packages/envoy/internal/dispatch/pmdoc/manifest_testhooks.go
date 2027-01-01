//go:build testhooks

package pmdoc

// Versions is e's since and creatable_since in the installed manifest, each 1 where the manifest
// says none, and false when the manifest does not declare e.
func (e Element) Versions() (BlockElementVersions, bool) {
	versions, declared := active.Load().versions[e]
	return versions, declared
}
