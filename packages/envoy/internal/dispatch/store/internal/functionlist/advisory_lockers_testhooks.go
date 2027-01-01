//go:build testhooks

package functionlist

import (
	"io/fs"
	"slices"
)

// AdvisoryLockers names, in order, each SQL function that the migrations of dir leave defined
// whose own body takes or tries an advisory lock, passing over a baseline as Read does.
func AdvisoryLockers(fsys fs.FS, dir string) ([]string, error) {
	definitions, err := readDefinitions(fsys, dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for sig, body := range definitions {
		if body.advisory && !slices.Contains(names, sig.name) {
			names = append(names, sig.name)
		}
	}
	slices.Sort(names)
	return names, nil
}
