package run

import (
	"fmt"
	"path"
	"slices"

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
	"github.com/cybermonklabs/legion/tools/quality/internal/gitx"
)

func Select(t Tool, env Env, changes []gitx.Change) (base, head []string, whole bool, err error) {
	var basePaths, headPaths []string
	for _, c := range changes {
		switch c.Status {
		case 'A':
			headPaths = append(headPaths, c.Path)
		case 'M':
			basePaths = append(basePaths, c.Path)
			headPaths = append(headPaths, c.Path)
		case 'D':
			basePaths = append(basePaths, c.Path)
		case 'R':
			basePaths = append(basePaths, c.OldPath)
			headPaths = append(headPaths, c.Path)
		default:
			return nil, nil, false, fmt.Errorf("change of %s has status %q, none of A, M, D and R", c.Path, c.Status)
		}
	}
	classes := census.ClassesOf(t.Name())
	if base, err = ofClasses(env, "base", basePaths, classes); err != nil {
		return nil, nil, false, err
	}
	if head, err = ofClasses(env, "head", headPaths, classes); err != nil {
		return nil, nil, false, err
	}
	for _, c := range changes {
		for _, p := range []string{c.Path, c.OldPath} {
			if p == "" || whole {
				continue
			}
			if whole, err = triggered(t.Triggers(), p); err != nil {
				return nil, nil, false, fmt.Errorf("%s: %w", t.Name(), err)
			}
		}
	}
	return base, head, whole, nil
}

func ofClasses(env Env, side string, paths, classes []string) ([]string, error) {
	got, err := env.Classes(side, paths)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range paths {
		if slices.Contains(classes, got[p]) {
			out = append(out, p)
		}
	}
	return out, nil
}

func triggered(patterns []string, p string) (bool, error) {
	name := path.Base(p)
	for _, pattern := range patterns {
		matched, err := path.Match(pattern, name)
		if err != nil {
			return false, fmt.Errorf("trigger %q: %w", pattern, err)
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}
