package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func pinnedIn(baseline pgmigrate.Migration, version int) *pgmigrate.Covered {
	if baseline.Baseline == nil {
		return nil
	}
	covers := baseline.Baseline.Covers
	at, covered := slices.BinarySearchFunc(covers, version, func(c pgmigrate.Covered, version int) int { return cmp.Compare(c.Version, version) })
	if !covered {
		return nil
	}
	return &covers[at]
}

func coversVersion(baseline pgmigrate.Migration, version int) bool {
	return pinnedIn(baseline, version) != nil
}

func coveredVersions(baseline pgmigrate.Migration) []int {
	versions := make([]int, len(baseline.Baseline.Covers))
	for i, c := range baseline.Baseline.Covers {
		versions[i] = c.Version
	}
	return versions
}

func versionOf(file string) (int, bool) {
	number, _, _ := strings.Cut(file, "_")
	version, err := strconv.Atoi(number)
	return version, err == nil
}

func holdsVersion(set []pgmigrate.Migration, version int) bool {
	return slices.ContainsFunc(set, func(m pgmigrate.Migration) bool { return m.Version == version })
}

func keepsFile(set []pgmigrate.Migration, version int, name string) bool {
	return slices.ContainsFunc(set, func(m pgmigrate.Migration) bool {
		return m.Version == version && (m.Name == name || slices.ContainsFunc(m.Replaces, func(replaced pgmigrate.Identity) bool { return replaced.Name == name }))
	})
}

func wholeSet(ctx context.Context, repo string, set []pgmigrate.Migration, dir string) (whole []pgmigrate.Migration, commits []string, err error) {
	newest, ok := pgmigrate.NewestBaseline(set)
	if !ok {
		return set, nil, nil
	}
	gone := map[int]string{}
	for _, c := range newest.Baseline.Covers {
		gone[c.Version] = c.Identity.Name
	}
	for _, m := range set {
		delete(gone, m.Version)
	}
	if len(gone) == 0 {
		return set, nil, nil
	}
	whole = slices.Clone(set)
	for from := newest.Baseline.From; len(gone) > 0; {
		files, err := archivedSet(ctx, repo, from, filepath.Join(dir, from))
		if err != nil {
			return nil, nil, err
		}
		older, err := pgmigrate.Load(files, "migrations")
		if err != nil {
			return nil, nil, fmt.Errorf("the set of %s: %w", from, err)
		}
		held := len(whole)
		for _, m := range older {
			if gone[m.Version] != "" && m.Baseline == nil {
				whole = append(whole, m)
				delete(gone, m.Version)
			}
		}
		if len(whole) > held {
			commits = append(commits, from)
		}
		if before, ok := pgmigrate.NewestBaseline(older); ok {
			from = before.Baseline.From
		} else if len(gone) > 0 {
			return nil, nil, fmt.Errorf("the baseline %s names %s, which the set lacks, and %s, the oldest commit that can hold it, lacks it too", newest.Name, gone[slices.Min(slices.Collect(maps.Keys(gone)))], from)
		}
	}
	slices.SortFunc(whole, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) })
	if err := pgmigrate.ValidateBaselines(whole); err != nil {
		return nil, nil, fmt.Errorf("the set with the covered files of its history: %w", err)
	}
	slices.Reverse(commits)
	return whole, commits, nil
}

func lostMigrations(ctx context.Context, repo string, main *trunk) ([]string, error) {
	deleted, err := gitLines(ctx, repo, "log", "--first-parent", "--no-renames", "--diff-filter=D", "--raw", "--no-abbrev", "--format=", main.newest.Baseline.From+".."+main.commit, "--", migrationsPath+"/*.up.sql")
	if err != nil {
		return nil, err
	}
	var lost []string
	for _, change := range deleted {
		change, file, _ := strings.Cut(change, "\t")
		name := path.Base(file)
		version, ok := versionOf(name)
		if !ok || keepsFile(main.set, version, name) || coversVersion(main.newest, version) {
			continue
		}
		text, err := gitText(ctx, repo, "cat-file", "blob", strings.Fields(change)[2])
		if err != nil {
			return nil, err
		}
		if pgmigrate.IsBaselineText(text) {
			continue
		}
		beside, err := alwaysBesideAnother(ctx, repo, main, version, file)
		if err != nil {
			return nil, err
		}
		if !beside {
			lost = append(lost, file)
		}
	}
	slices.Sort(lost)
	return slices.Compact(lost), nil
}

// alwaysBesideAnother reports whether each commit of main that added file already held the migration
// that has its number now. No set with two files of one number loads, so no server of main ran file.
func alwaysBesideAnother(ctx context.Context, repo string, main *trunk, version int, file string) (bool, error) {
	at := slices.IndexFunc(main.set, func(m pgmigrate.Migration) bool { return m.Version == version })
	if at < 0 {
		return false, nil
	}
	added, err := gitLines(ctx, repo, "log", "--first-parent", "--no-renames", "--diff-filter=A", "--format=%H", main.newest.Baseline.From+".."+main.commit, "--", file)
	if err != nil {
		return false, err
	}
	for _, commit := range added {
		held, err := gitLines(ctx, repo, "ls-tree", "--name-only", commit, "--", migrationsPath+"/"+main.set[at].Name)
		if err != nil || len(held) == 0 {
			return false, err
		}
	}
	return len(added) > 0, nil
}

func (c *nextCut) refuseLostMigrations(ctx context.Context, main *trunk) error {
	lost, err := lostMigrations(ctx, c.repo, main)
	if err != nil || len(lost) == 0 {
		return err
	}
	return fmt.Errorf("main deleted these migrations, and its newest baseline %s does not name them:\n     %s\nA new baseline would lose their work, so main must get each of them back first, with the same name and the same text. If another file of main has the number of one of them, main cannot hold both. If it is the same migration under a new name, give it a `-- replaces:` line that names the deleted file. If it is another migration, it needs a number of its own", main.newest.Name, strings.Join(lost, "\n     "))
}
