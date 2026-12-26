package contractsource

import (
	"fmt"
	"path"
	"slices"
)

// SelectProgram narrows one verified load to the packages that inputs declares. It refuses inputs
// whose closure is not the one the narrowed packages build from, as Load does.
func SelectProgram(program *Program, inputs Inputs) (*Program, error) {
	selected := *program
	selected.Inputs, selected.Packages, selected.SourcePackages = inputs, nil, nil
	for i, pkg := range program.SourcePackages {
		if slices.Contains(inputs.Build.Patterns, "./"+path.Base(pkg.PkgPath)) {
			selected.Packages = append(selected.Packages, program.Packages[i])
			selected.SourcePackages = append(selected.SourcePackages, pkg)
		}
	}
	if len(selected.SourcePackages) != len(inputs.Build.Patterns) {
		return nil, fmt.Errorf("the load holds %d of the packages %q", len(selected.SourcePackages), inputs.Build.Patterns)
	}
	files, digest, err := closure(program.Root, program.ToolchainRoot, selected.SourcePackages)
	if err != nil {
		return nil, err
	}
	if digest != inputs.ClosureDigest {
		return nil, fmt.Errorf("closure_digest of %q differs from its declared inputs", inputs.Build.Patterns)
	}
	selected.SourceFiles = files
	return &selected, nil
}
