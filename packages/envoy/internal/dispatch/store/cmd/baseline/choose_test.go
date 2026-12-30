package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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

func TestTheSourceIsTheNewestCommitOfMainThatEveryDatabaseRanInFull(t *testing.T) {
	t.Parallel()
	const a, b, c, late, later, baseline = "0001_a.up.sql", "0002_b.up.sql", "0005_c.up.sql", "0003_late.up.sql", "0007_later.up.sql", "0004_baseline.up.sql"
	first := crafted{a: "select 1;\n", b: "select 2;\n"}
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
	const wait, repair = "Wait for a deploy", "For each row that a file does not accept"
	if _, err := chooseSource(context.Background(), repo.dir, atBaseline, second.load(t), []deployed{ranFiles(t, "production", second, a, b)}); err == nil || !strings.Contains(err.Error(), "no file to add") || strings.Contains(err.Error(), wait) {
		t.Errorf("where every database ran every file and the newest baseline covers them, the answer is %v; want that there is no file to add", err)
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
		{"a database lacks a file that the newest baseline covers", []deployed{ranFiles(t, "production", fifth, a, b, c), ranFiles(t, "staging", fifth, a, c)}, "", 0, 0, []string{"staging", b, baseline, wait}, repair},
		{"a database records another identity", []deployed{refused}, "", 0, 0, []string{"staging", c, foreign, repair}, wait},
		{"a database records another identity of a file that the newest baseline covers", []deployed{refusedCovered}, "", 0, 0, []string{"staging", b, foreign, baseline, repair}, wait},
		{"one database lacks a covered file and another records another identity of it", []deployed{ranFiles(t, "production", fifth, a, c), refusedCovered}, "", 0, 0, []string{"production did not run " + b, foreign, wait, repair}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			chosen, err := chooseSource(context.Background(), repo.dir, tip, fifth.load(t), row.databases)
			if row.commit == "" {
				var none noCut
				if !errors.As(err, &none) {
					t.Fatalf("chooseSource answers %+v, %v; want that no cut is possible now", chosen, err)
				}
				for _, words := range row.says {
					if !strings.Contains(err.Error(), words) {
						t.Errorf("the answer %q does not hold %q", err, words)
					}
				}
				if row.not != "" && strings.Contains(err.Error(), row.not) {
					t.Errorf("the answer %q holds %q, which is no remedy here", err, row.not)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if chosen.commit != row.commit || chosen.cut != row.cut || chosen.files != row.files {
				t.Errorf("chose %+v; want commit %s, cut %d and %d files", chosen, row.commit, row.cut, row.files)
			}
		})
	}
}
