package main

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sync"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// sourceBuild is the driver of a source commit (sourceDriverMain) and the text its runner
// applied of each file of the commit's set, by version (driverAppliedTexts).
type sourceBuild struct {
	driver  string
	applied map[int]string
}

// sourceBuilds holds the driver of each source commit and the texts its runner applied, built once
// for every reader that holds it: both halves of the proof read the newest baseline's source
// commit, and a build takes about a minute. Its lock holds a second reader of a commit until the
// first has built it.
type sourceBuilds struct {
	dir   string
	mu    sync.Mutex
	built map[string]sourceBuild
}

// build is the source build of commit, a commit of the checkout repo, built into b's directory
// with toolchain (buildDriverMain) the first time it is asked for.
func (b *sourceBuilds) build(ctx context.Context, repo, commit, toolchain string) (sourceBuild, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if built, ok := b.built[commit]; ok {
		return built, nil
	}
	driver, err := buildDriverMain(ctx, repo, commit, filepath.Join(b.dir, "source-driver-"+commit), sourceDriverMain, toolchain)
	if err != nil {
		return sourceBuild{}, err
	}
	applied, err := driverAppliedTexts(ctx, driver)
	if err != nil {
		return sourceBuild{}, err
	}
	if b.built == nil {
		b.built = map[string]sourceBuild{}
	}
	built := sourceBuild{driver: driver, applied: applied}
	b.built[commit] = built
	return built, nil
}

func applySourceTexts(set []pgmigrate.Migration, applied map[int]string) error {
	if len(applied) != len(set) {
		return fmt.Errorf("the source runner reports %d applied texts for %d migration files", len(applied), len(set))
	}
	for _, m := range set {
		if _, ok := applied[m.Version]; !ok {
			return fmt.Errorf("the source runner reports no applied text for version %d (%s)", m.Version, m.Name)
		}
	}
	return pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{Versions: applied})
}

// sourceSet is the set of commit, a commit of the checkout repo, archived into dir: its files,
// their migrations as the commit's own runner records them (applySourceTexts), and the commit's
// source build, which builds holds. check, where it is not nil, judges the loaded set before the
// build, which takes about a minute, so a refused input costs no build.
func sourceSet(ctx context.Context, repo, commit, dir string, builds *sourceBuilds, toolchain string, check func([]pgmigrate.Migration) error) (fs.FS, []pgmigrate.Migration, sourceBuild, error) {
	files, err := archivedSet(ctx, repo, commit, dir)
	if err != nil {
		return nil, nil, sourceBuild{}, err
	}
	set, err := pgmigrate.Load(files, "migrations")
	if err != nil {
		return nil, nil, sourceBuild{}, fmt.Errorf("the set of %s: %w", commit, err)
	}
	if check != nil {
		if err := check(set); err != nil {
			return nil, nil, sourceBuild{}, err
		}
	}
	built, err := builds.build(ctx, repo, commit, toolchain)
	if err != nil {
		return nil, nil, sourceBuild{}, err
	}
	if err := applySourceTexts(set, built.applied); err != nil {
		return nil, nil, sourceBuild{}, fmt.Errorf("the set of %s: %w", commit, err)
	}
	return files, set, built, nil
}
