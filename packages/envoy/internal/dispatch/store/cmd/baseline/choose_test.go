package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func ranFiles(t *testing.T, name string, set crafted, files ...string) deployed {
	t.Helper()
	database := deployed{name: name}
	for _, m := range set.load(t) {
		if slices.Contains(files, m.Name) {
			database.rows = append(database.rows, pgmigrate.Recorded{Version: m.Version, Identity: m.Identity(), Applied: m.AppliedChecksum()})
		}
	}
	if len(database.rows) != len(files) {
		t.Fatalf("the set holds %d of the files %q", len(database.rows), files)
	}
	return database
}

func baselineOver(t *testing.T, set crafted, files ...string) string {
	t.Helper()
	var covers []pgmigrate.Covered
	for _, m := range set.load(t) {
		if slices.Contains(files, m.Name) {
			covers = append(covers, pgmigrate.CoveredRecord(m))
		}
	}
	return pgmigrate.Baseline{From: strings.Repeat("a", 40), Release: strings.Repeat("b", 40), Covers: covers}.Header() + "select 1;\n"
}

func inOrder(text string, words ...string) bool {
	for _, w := range words {
		_, after, found := strings.Cut(text, w)
		if !found {
			return false
		}
		text = after
	}
	return true
}

func TestTheSourceIsTheNewestCommitOfMainThatEveryDatabaseRanInFull(t *testing.T) {
	t.Parallel()
	const a, b, c, late, later, baseline = "0001_a.up.sql", "0002_b.up.sql", "0005_c.up.sql", "0003_late.up.sql", "0007_later.up.sql", "0004_baseline.up.sql"
	first := crafted{a: "select 1;\n", b: "select 2;\n", "0001_a.down.sql": "select 1;\n"}
	second := first.with(crafted{baseline: baselineOver(t, first, a, b)})
	third := second.with(crafted{c: "select 5;\n"})
	fourth := third.with(crafted{late: "select 3;\n"})
	fifth := fourth.with(crafted{later: "select 7;\n"})

	repo := newScratchRepo(t)
	repo.commit(first)
	atBaseline := repo.commit(second)
	repo.commit(third)
	unrelated := repo.commit(third)
	withLate := repo.commit(fourth)
	tip := repo.commit(fifth)
	repo.setMain(tip)

	foreign := strings.Repeat("0", 64)
	refused := ranFiles(t, "staging", fifth, a, b, c, late)
	refused.rows[3].Identity.Checksum = foreign
	refusedCovered := ranFiles(t, "staging", fifth, a, b, c)
	refusedCovered.rows[1].Identity.Checksum = foreign
	refusedAndLacks := ranFiles(t, "staging", fifth, a, c)
	refusedAndLacks.rows[1].Identity.Checksum = foreign
	refusedLater := ranFiles(t, "staging", fifth, a, b, later)
	refusedLater.rows[2].Identity.Checksum = foreign
	refusedBaseline := ranFiles(t, "production", second, a, b, baseline)
	refusedBaseline.rows[2].Identity.Checksum = foreign
	const wait, repair = "Wait for a deploy", "For each row that a file does not accept"
	if _, err := chooseSource(context.Background(), repo.dir, atBaseline, second.load(t), []deployed{ranFiles(t, "production", second, a, b)}); err == nil || !strings.HasSuffix(err.Error(), "no file to add before main gets a new migration.") {
		t.Errorf("where every database ran every file and the newest baseline covers them, the answer is %v; want that there is no file to add, and no more", err)
	}
	if chosen, err := chooseSource(context.Background(), repo.dir, atBaseline, second.load(t), []deployed{refusedBaseline}); err == nil || !inOrder(strings.Join(chosen.refused, "\n")+err.Error(), "production records "+baseline, foreign, "no file to add", repair, "run this command again") {
		t.Errorf("where the row of the newest baseline is refused, the answer is %v; want that row", err)
	}
	var none noCut
	if _, err := chooseSource(context.Background(), t.TempDir(), atBaseline, second.load(t), []deployed{ranFiles(t, "production", second, a, b)}); err == nil || errors.As(err, &none) {
		t.Errorf("where git does not answer, the answer is %v; want its failure", err)
	}
	alone := newScratchRepo(t)
	if _, err := chooseSource(context.Background(), alone.dir, alone.commit(third), third.load(t), []deployed{ranFiles(t, "production", third, a, b)}); err == nil || !strings.Contains(err.Error(), "production did not run "+c) {
		t.Errorf("where the first commit of main holds a file that did not run, the answer is %v; want that file", err)
	}
	odd := newScratchRepo(t)
	odd.commit(third.with(crafted{"notes.up.sql": "select 5;\n"}))
	if _, err := chooseSource(context.Background(), odd.dir, odd.commit(fifth), fifth.load(t), []deployed{ranFiles(t, "production", fifth, a, b, c)}); err == nil || !strings.Contains(err.Error(), "notes.up.sql at ") {
		t.Errorf("where a commit of main holds a migration with no version, the answer is %v; want that file", err)
	}
	const older = "0003_baseline.up.sql"
	whole := first.with(crafted{older: baselineOver(t, first, a), baseline: baselineOver(t, first, a, b), c: "select 5;\n"})
	lost := newScratchRepo(t)
	lost.commit(first)
	withAll := lost.commit(whole)
	withLater := whole.with(crafted{later: "select 7;\n"}).without(older)
	lacksAll := lost.commit(withLater.without(a, b))
	for _, row := range []struct {
		name   string
		ran    []string
		commit string
		cut    int
		files  int
	}{
		{"ran every file of a main that lacks the covered files", []string{a, b, c, later}, lacksAll, 7, 4},
		{"ran the files of a commit with an older baseline that main lost", []string{a, b, c}, withAll, 5, 3},
	} {
		chosen, err := chooseSource(context.Background(), lost.dir, lacksAll, withLater.load(t), []deployed{ranFiles(t, "production", withLater, row.ran...)})
		if want := (sourceChoice{commit: row.commit, cut: row.cut, files: row.files, filesOfMain: 4}); err != nil || !reflect.DeepEqual(chosen, want) {
			t.Errorf("where a database %s, the choice is %+v, %v; want %+v", row.name, chosen, err, want)
		}
	}
	lacksB := lost.commit(withLater.without(b))
	for _, row := range []struct {
		name, main string
		databases  []deployed
		says       []string
		not        string
	}{
		{"a covered file that main lacks", lacksAll, []deployed{ranFiles(t, "production", withLater, a, c, later)},
			[]string{"production did not run " + b, "main no longer holds", "on production " + store.ReleasesWithCoveredFiles + " that still holds them", "read the table of each database again"}, wait},
		{"a covered file that main lacks, and another database one that main holds", lacksB, []deployed{ranFiles(t, "production", withLater, c, later), ranFiles(t, "staging", withLater, b, c, later)},
			[]string{"production did not run " + b, "staging did not run " + a, "on production " + store.ReleasesWithCoveredFiles + " that still holds them", wait + " on staging that", "read the table of each database again"}, "on staging " + store.ReleasesWithCoveredFiles},
	} {
		var none noCut
		if _, err := chooseSource(context.Background(), lost.dir, row.main, withLater.load(t), row.databases); !errors.As(err, &none) || !inOrder(err.Error(), row.says...) || strings.Contains(err.Error(), row.not) {
			t.Errorf("where a database did not run %s, the answer is %v; want %q, and not %q", row.name, err, row.says, row.not)
		}
	}
	const named, squash = "0006_baseline.up.sql", "0004_squash.up.sql"
	namedLikeOne := third.with(crafted{named: "select 6;\n"})
	otherName := first.with(crafted{squash: second[baseline]})
	alike := newScratchRepo(t)
	alike.commit(second)
	withoutIt := alike.commit(third)
	withIt := alike.commit(namedLikeOne)
	alike.commit(otherName)
	withC := alike.commit(otherName.with(crafted{c: third[c]}))
	for _, row := range []struct {
		name, main string
		set        crafted
		ran        []string
		commit     string
		cut, files int
	}{
		{"an ordinary migration has the name of a baseline", withIt, namedLikeOne, []string{a, b, c, named}, withIt, 6, 4},
		{"no database ran an ordinary migration with the name of a baseline", withIt, namedLikeOne, []string{a, b, c}, withoutIt, 5, 3},
		{"a baseline has the name of an ordinary migration", withC, otherName.with(crafted{c: third[c]}), []string{a, b, squash, c}, withC, 5, 3},
	} {
		if chosen, err := chooseSource(context.Background(), alike.dir, row.main, row.set.load(t), []deployed{ranFiles(t, "production", row.set, row.ran...)}); err != nil || chosen.commit != row.commit || chosen.cut != row.cut || chosen.files != row.files {
			t.Errorf("where %s, the choice is %+v, %v; want commit %s, cut %d and %d files", row.name, chosen, err, row.commit, row.cut, row.files)
		}
	}
	for _, row := range []struct {
		name      string
		databases []deployed
		commit    string
		cut       int
		files     int
		says      []string
		not       string
	}{
		{"one database lacks a file that merged late", []deployed{ranFiles(t, "production", fifth, a, b, c, late, later), ranFiles(t, "staging", fifth, a, b, c)}, unrelated, 5, 3, nil, ""},
		{"every database ran a commit and no later file", []deployed{ranFiles(t, "production", fifth, a, b, c, late)}, withLate, 5, 4, nil, ""},
		{"every database ran the tip", []deployed{ranFiles(t, "production", fifth, a, b, c, late, later)}, tip, 7, 5, nil, ""},
		{"nothing newer than the newest baseline ran", []deployed{ranFiles(t, "production", fifth, a, b)}, "", 0, 0, []string{"production", late, wait}, repair},
		{"a database lacks a file that the newest baseline covers", []deployed{ranFiles(t, "production", fifth, a, b, c), ranFiles(t, "staging", fifth, a, c)}, "", 0, 0, []string{baseline, "staging did not run " + b, wait + " on staging"}, repair},
		{"a database records another identity", []deployed{refused}, "", 0, 0, []string{"staging records " + c, "before any deploy", foreign, "no more files", repair}, wait},
		{"a database records another identity of a file that the newest baseline covers", []deployed{refusedCovered}, "", 0, 0, []string{"staging records " + b, foreign, baseline, repair}, wait},
		{"a database records another identity and did not run a file", []deployed{refusedLater}, "", 0, 0, []string{"staging records " + later, foreign, "staging did not run " + late, "before the row is repaired", repair}, wait},
		{"a database records another identity and did not run a covered file", []deployed{refusedAndLacks}, "", 0, 0, []string{"staging records " + c, foreign, baseline, "staging did not run " + b, "before the row is repaired", repair}, wait},
		{"one database only lacks a file, and another records another identity too", []deployed{ranFiles(t, "production", fifth, a, b), refusedLater}, "", 0, 0, []string{"staging records " + later, "production did not run " + late, "staging did not run " + late, repair, wait + " on production that"}, ""},
		{"one database lacks a covered file and another records another identity of it", []deployed{ranFiles(t, "production", fifth, a, c), refusedCovered}, "", 0, 0, []string{foreign, "production did not run " + b, repair, wait}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chosen, err := chooseSource(context.Background(), repo.dir, tip, fifth.load(t), row.databases)
			if row.commit == "" {
				var none noCut
				if !errors.As(err, &none) {
					t.Fatalf("chooseSource answers %+v, %v; want that no cut is possible now", chosen, err)
				}
				if answer := strings.Join(chosen.refused, "\n") + err.Error(); !inOrder(answer, row.says...) {
					t.Errorf("the answer %q does not hold %q, in this order", answer, row.says)
				}
				if row.not != "" && strings.Contains(err.Error(), row.not) {
					t.Errorf("the answer %q holds %q, which is no remedy here", err, row.not)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(chosen.refused) != 0 {
				t.Errorf("the choice names the rows %q; want none", chosen.refused)
			}
			if chosen.commit != row.commit || chosen.cut != row.cut || chosen.files != row.files {
				t.Errorf("chose %+v; want commit %s, cut %d and %d files", chosen, row.commit, row.cut, row.files)
			}
		})
	}
}
