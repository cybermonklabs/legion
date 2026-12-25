package tables

import (
	"io/fs"
	"slices"
)

type Coverage struct {
	Pattern string
	Loads   bool
	Lints   bool
}

func CoverageOf(repo fs.FS, patterns []string) ([]Coverage, error) {
	set, tree, err := readLintTree(repo)
	if err != nil {
		return nil, err
	}
	targets, err := set.lintTargets(tree)
	if err != nil {
		return nil, err
	}
	walked, err := set.TreePackages()
	if err != nil {
		return nil, err
	}
	var loaded []string
	for _, pkg := range walked {
		if tree.loads(pkg) {
			loaded = append(loaded, pkg.Dir)
		}
	}
	coverage := make([]Coverage, 0, len(patterns))
	for _, pattern := range patterns {
		match := matchers([]string{pattern})
		covers := func(dir string) bool { rel, _ := EnvoyRel(dir); return covered(match, rel) }
		coverage = append(coverage, Coverage{Pattern: pattern, Loads: slices.ContainsFunc(loaded, covers), Lints: slices.ContainsFunc(targets, covers)})
	}
	return coverage, nil
}

func LoadingPatterns(repo fs.FS, patterns []string) ([]string, error) {
	coverage, err := CoverageOf(repo, patterns)
	if err != nil {
		return nil, err
	}
	var loading []string
	for _, pattern := range coverage {
		if pattern.Loads {
			loading = append(loading, pattern.Pattern)
		}
	}
	return loading, nil
}
