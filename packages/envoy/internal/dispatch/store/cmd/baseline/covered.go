package main

import (
	"cmp"
	"context"
	"errors"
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

type lostMigration struct {
	pgmigrate.Migration
	rivals []pgmigrate.Migration
}

func (l lostMigration) moved() bool {
	return slices.ContainsFunc(l.rivals, func(rival pgmigrate.Migration) bool { return rival.Version != l.Version })
}

func rowsDecide(lost []lostMigration) bool {
	return slices.ContainsFunc(lost, func(gone lostMigration) bool { return len(gone.rivals) > 0 })
}

func lostMigrations(ctx context.Context, repo string, main *trunk) ([]lostMigration, error) {
	deleted, err := gitLines(ctx, repo, "log", "--first-parent", "--no-renames", "--diff-filter=D", "--raw", "--no-abbrev", "--format=", main.newest.Baseline.From+".."+main.commit, "--", migrationsPath+"/*.up.sql")
	if err != nil {
		return nil, err
	}
	var lost []lostMigration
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
		if beside {
			continue
		}
		gone := lostMigration{Migration: pgmigrate.Migration{Version: version, Name: name}}
		for _, m := range main.set {
			if (m.Version == version) != sameWork(name, text, m) {
				gone.rivals = append(gone.rivals, m)
			}
		}
		lost = append(lost, gone)
	}
	slices.SortStableFunc(lost, func(a, b lostMigration) int { return cmp.Compare(a.Name, b.Name) })
	return slices.CompactFunc(lost, func(a, b lostMigration) bool { return a.Name == b.Name }), nil
}

func sameWork(name, text string, m pgmigrate.Migration) bool {
	old, _, _ := strings.Cut(name, "_")
	number, _, _ := strings.Cut(m.Name, "_")
	return strings.ReplaceAll(text, old, number) == strings.ReplaceAll(m.SQL, old, number)
}

func alwaysBesideAnother(ctx context.Context, repo string, main *trunk, version int, file string) (bool, error) {
	at := slices.IndexFunc(main.set, func(m pgmigrate.Migration) bool { return m.Version == version })
	if at < 0 {
		return false, nil
	}
	from, keeper := main.newest.Baseline.From, migrationsPath+"/"+main.set[at].Name
	touched, err := gitLines(ctx, repo, "log", "--first-parent", "--no-renames", "--format=%H", from+".."+main.commit, "--", file, keeper)
	if err != nil {
		return false, err
	}
	stood := false
	for _, commit := range append(touched, from) {
		held, err := gitLines(ctx, repo, "ls-tree", "--name-only", commit, "--", file, keeper)
		if err != nil {
			return false, err
		}
		if !slices.Contains(held, file) {
			continue
		}
		if commit == from || !slices.Contains(held, keeper) {
			return false, nil
		}
		stood = true
	}
	return stood, nil
}

func recordedBy(databases []deployed, m pgmigrate.Migration) string {
	var names []string
	for _, database := range databases {
		if slices.ContainsFunc(database.rows, func(row pgmigrate.Recorded) bool {
			return row.Version == m.Version && row.Unnamed || keepsFile([]pgmigrate.Migration{m}, row.Version, row.Identity.Name)
		}) {
			names = append(names, database.name)
		}
	}
	return strings.Join(names, " and ")
}

func refuseLost(lost []lostMigration, newest string, databases []deployed) error {
	var back, pairs []string
	for _, gone := range lost {
		by, file := recordedBy(databases, gone.Migration), migrationsPath+"/"+gone.Name
		if by == "" {
			if !gone.moved() {
				back = append(back, file)
			}
			continue
		}
		file += " (recorded by " + by + ")"
		at := len(pairs)
		for _, rival := range gone.rivals {
			if by := recordedBy(databases, rival); by != "" {
				pairs = append(pairs, fmt.Sprintf("%s, and %s (recorded by %s)", file, rival.Name, by))
			}
		}
		if len(pairs) == at {
			back = append(back, file)
		}
	}
	if len(back)+len(pairs) == 0 {
		return nil
	}
	text := "main deleted these migrations, and its newest baseline " + newest + " does not name them:\n     " + strings.Join(slices.Concat(back, pairs), "\n     ")
	if len(back) > 0 {
		text += "\n" + lostBack
	}
	if len(pairs) > 0 {
		text += "\n" + lostPairs
	}
	return errors.New(text)
}

const lostBack = `A new baseline would lose their work, so main must get each of them back first, with the same name and the same text.
If main moved the work of a deleted file to another number, delete the file with that number. A database recorded the migration under its old number, so it would run the work a second time.
If a file of main has the number of a deleted one, read that file:
  - If it is the same migration under a new name, do not bring the deleted file back. Give the file of main a ` + "`-- replaces:`" + ` line that names the deleted one.
  - If it is another migration, two files cannot share a number. The one that the databases recorded under it keeps it, and the other one needs a number of its own. So where the list names a database beside the deleted file, move the file of main. Else bring the deleted file back under a new number.
    Give the file that moves its new number in its name and wherever its text names it, and change nothing else.
    The cut goes through once each deployed database ran that file under its new number. Until then, it can stop with the words "share version". The next deploy ends that.`

const lostPairs = `Where the list names two files in one line, a database recorded each of them. This command prints no step for that, because a wrong one makes a database run the work a second time, or never. A person must decide what main and the databases need.`
