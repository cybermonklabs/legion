package contractsource

import (
	"fmt"
	"path"
)

// SelectProgram narrows one load to its package in the directory name, so that no other package of it
// can cause or hide a verdict.
func SelectProgram(program *Program, name string) (*Program, error) {
	selected := *program
	selected.Inputs.Build.Patterns = []string{"./" + name}
	selected.Packages, selected.SourcePackages = nil, nil
	for i, pkg := range program.SourcePackages {
		if path.Base(pkg.PkgPath) == name {
			selected.Packages = append(selected.Packages, program.Packages[i])
			selected.SourcePackages = append(selected.SourcePackages, pkg)
		}
	}
	if len(selected.SourcePackages) != 1 {
		return nil, fmt.Errorf("the load holds %d packages named %q", len(selected.SourcePackages), name)
	}
	var err error
	selected.Inputs.BuildDigest, err = buildDigest(selected.Inputs.Build, selected.Inputs.GoVersion)
	return &selected, err
}
