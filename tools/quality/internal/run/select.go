package run

import (
	"context"
	"fmt"
	"path"
	"slices"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// Select is step (1) of Execute alone: the changed files of the tool's classes
// (census.ClassesOf) on each side, and whether a changed path's base name matches one of the
// tool's triggers. The head side's files are the paths a change adds, modifies or renames to; the
// base side's are the paths it modifies, deletes or renames from; each path's class is read at
// its own side. `quality report` calls it for every tool before it installs anything, so a change
// that selects no tool ends with nothing installed.
func Select(ctx context.Context, t Tool, env Env, changes []gitx.Change) (base, head []string, whole bool, err error) {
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
	if base, err = ofClasses(ctx, env, "base", basePaths, classes); err != nil {
		return nil, nil, false, err
	}
	if head, err = ofClasses(ctx, env, "head", headPaths, classes); err != nil {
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

// ofClasses is the paths whose class at side is one of classes, in their order.
func ofClasses(ctx context.Context, env Env, side string, paths, classes []string) ([]string, error) {
	got, err := env.Classes(ctx, side, paths)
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
