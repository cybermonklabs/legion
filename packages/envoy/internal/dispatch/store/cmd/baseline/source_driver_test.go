package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheCutReadsThePinnedSourcesAppliedTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := testServer(t)
	const name = "0001_seed.up.sql"
	original := "create table pinned_seed (id integer primary key);\n"
	set := crafted{name: "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(original)) + "\n" + original}
	repo := newScratchRepo(t)
	first := repo.commit(set)
	if err := writeFixtureModule(repo.dir, false); err != nil {
		t.Fatal(err)
	}
	second := repo.commit(set)
	repo.setMain(second)
	want := []string{pgmigrate.Checksum([]byte(original)), pgmigrate.Checksum([]byte(set[name]))}
	for i, commit := range []string{first, second} {
		driver, err := buildSourceDriver(ctx, repo.dir, commit, filepath.Join(t.TempDir(), "driver"))
		if err != nil {
			t.Fatal(err)
		}
		texts, err := driverAppliedTexts(ctx, driver)
		if err != nil {
			t.Fatal(err)
		}
		if len(texts) != 1 || texts[1] != want[i] {
			t.Fatalf("source %s reports %v; want only version 1's applied text %s", commit, texts, want[i])
		}
		database := testDatabase(t, server)
		if err := runDriver(ctx, driver, database.url); err != nil {
			t.Fatal(err)
		}
		rows, err := readVersionRows(ctx, database.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if applied, ok := rows.cell("1", "applied_checksum"); !ok || applied == nil || *applied != texts[1] {
			t.Fatalf("the source runner's row differs from its metadata: %v", applied)
		}
	}

	for i, commit := range []string{first, second} {
		text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: first, cut: 1, version: cutVersion})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, " applied sha256:"+want[i]+"\n") {
			t.Errorf("cut from %s does not pin its source runner's applied text", commit)
		}
		withBaseline := set.with(crafted{baselineName(cutVersion): text})
		head, err := pgmigrate.Load(withBaseline.fs(), "migrations")
		if err != nil {
			t.Fatal(err)
		}
		p := &proof{
			log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir(),
			head: headSet{migrations: head, migrate: func(ctx context.Context, opened *store.Store) error {
				return opened.MigrateSetWithAppliedTexts(ctx, withBaseline.fs(), map[int]string{1: want[i]})
			}},
		}
		baseline := migration(t, head, baselineName(cutVersion))
		if findings, err := p.history(ctx, baseline); err != nil || len(findings) != 0 {
			t.Fatalf("history with source %s: %v%s", commit, err, findingsOf(findings))
		}
		if findings, err := p.upgrade(ctx, baseline); err != nil || len(findings) != 0 {
			t.Fatalf("upgrade with source %s: %v%s", commit, err, findingsOf(findings))
		}
	}
}

func TestApplySourceTextsRefusesIncompleteExtraAndRefusedMetadata(t *testing.T) {
	t.Parallel()
	set := crafted{
		"0001_a.up.sql": "create table a (id integer primary key);\n",
		"0002_b.up.sql": "create table b (id integer primary key);\n",
	}
	loaded, err := pgmigrate.Load(set.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	sum1, sum2 := loaded[0].Checksum, loaded[1].Checksum
	for name, tc := range map[string]struct {
		applied map[int]string
		want    string
	}{
		"missing version":           {applied: map[int]string{1: sum1}, want: "reports 1 applied texts for 2 migration files"},
		"extra version":             {applied: map[int]string{1: sum1, 2: sum2, 3: sum1}, want: "reports 3 applied texts for 2 migration files"},
		"same count with wrong key": {applied: map[int]string{1: sum1, 3: sum2}, want: "no applied text for version 2"},
		"refused checksum":          {applied: map[int]string{1: sum1, 2: pgmigrate.Checksum([]byte("unaccepted"))}, want: "neither is nor names in a replaces line"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fresh, err := pgmigrate.Load(set.fs(), "migrations")
			if err != nil {
				t.Fatal(err)
			}
			err = applySourceTexts(fresh, tc.applied)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("applySourceTexts = %v; want error naming %q", err, tc.want)
			}
		})
	}
}

func TestAnOlderCheckpointProvesUnderALaterHeadAndRefusesWrongPinnedAppliedText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := testServer(t)
	const name1 = "0001_seed.up.sql"
	original1 := "create table pinned_seed (id integer primary key);\n"
	edited1 := "-- replaces: " + name1 + " sha256:" + pgmigrate.Checksum([]byte(original1)) + "\n" + original1
	const name2 = "0002_later.up.sql"
	original2 := "create table later_tbl (id integer primary key);\n"
	edited2 := "-- replaces: " + name2 + " sha256:" + pgmigrate.Checksum([]byte(original2)) + "\n" + original2

	repo := newScratchRepo(t)
	if err := writeFixtureModuleNamed(repo.dir, true, false); err != nil {
		t.Fatal(err)
	}
	release := repo.commit(crafted{name1: original1})
	if err := writeFixtureModuleNamed(repo.dir, true, true); err != nil {
		t.Fatal(err)
	}
	sourceCommit := repo.commit(crafted{name1: edited1})
	repo.setMain(sourceCommit)

	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{
		server: server, repo: repo.dir, from: sourceCommit, release: release, cut: 1, version: cutVersion,
	})
	if err != nil {
		t.Fatal(err)
	}

	laterHeadFiles := crafted{
		name1:                    edited1,
		name2:                    edited2,
		baselineName(cutVersion): text,
	}
	laterHead, err := pgmigrate.Load(laterHeadFiles.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p := &proof{
		log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir(),
		head: headSet{migrations: laterHead, migrate: func(ctx context.Context, opened *store.Store) error {
			return opened.MigrateSetWithAppliedTexts(ctx, laterHeadFiles.fs(), map[int]string{
				1: pgmigrate.Checksum([]byte(original1)),
				2: pgmigrate.Checksum([]byte(edited2)),
			})
		}},
	}
	baseline := migration(t, laterHead, baselineName(cutVersion))
	if findings, err := p.history(ctx, baseline); err != nil || len(findings) != 0 {
		t.Fatalf("history under later head: %v%s", err, findingsOf(findings))
	}
	if findings, err := p.upgrade(ctx, baseline); err != nil || len(findings) != 0 {
		t.Fatalf("upgrade from Open/Migrate-only release under later head: %v%s", err, findingsOf(findings))
	}

	wrongText := strings.Replace(text, " applied sha256:"+pgmigrate.Checksum([]byte(original1))+"\n", " applied sha256:"+pgmigrate.Checksum([]byte(edited1))+"\n", 1)
	if wrongText == text {
		t.Fatal("failed to rewrite manifest applied checksum for control")
	}
	wrongFiles := crafted{name1: edited1, baselineName(cutVersion): wrongText}
	wrongLoaded, err := pgmigrate.Load(wrongFiles.fs(), "migrations")
	if err != nil {
		t.Fatalf("control baseline must still load: %v", err)
	}
	wrongBaseline := migration(t, wrongLoaded, baselineName(cutVersion))
	control := &proof{log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir(), head: p.head}
	findings, err := control.history(ctx, wrongBaseline)
	if err != nil {
		t.Fatalf("history control errored instead of finding: %v", err)
	}
	if !hasFinding(findings, "coverage", "pins", "records") || !hasFinding(findings, "versions", "applied_checksum") {
		t.Errorf("history control findings = %s; want both coverage and versions findings", findingsOf(findings))
	}
}

// The release a baseline pins holds 0001 alone, and the commit it was cut from adds 0002, so a cut
// through 0002 covers a file the release never shipped: the upgrade proof names it, though C, which
// the release migrated, then applies 0002 as a step and the rest of the upgrade holds. A cut through
// 0001, which the release holds, passes.
func TestTheUpgradeRefusesABaselineThatCoversAFileItsReleaseLacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := testServer(t)
	held := crafted{"0001_held.up.sql": "create table held_t (id integer primary key);\n"}
	set := held.with(crafted{"0002_unreleased.up.sql": "create table unreleased_t (id integer primary key);\n"})
	repo := newScratchRepo(t)
	release := repo.commit(held)
	from := repo.commit(set)
	repo.setMain(from)
	for _, row := range []struct {
		name    string
		cut     int
		refused bool
	}{
		{"a cut through a file the release holds", 1, false},
		{"a cut through a file the release lacks", 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: release, cut: row.cut, version: cutVersion})
			if err != nil {
				t.Fatalf("cut: %v", err)
			}
			head := set.with(crafted{baselineName(cutVersion): text})
			loaded := head.load(t)
			p := &proof{log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir(),
				head: headSet{migrations: loaded, migrate: func(ctx context.Context, opened *store.Store) error {
					return opened.MigrateSetWithAppliedTexts(ctx, head.fs(), head.appliedTexts(t))
				}}}
			findings, err := p.upgrade(ctx, migration(t, loaded, baselineName(cutVersion)))
			if err != nil {
				t.Fatalf("the upgrade: %v", err)
			}
			named := hasFinding(findings, "coverage", "0002_unreleased.up.sql", release)
			switch {
			case row.refused && !named:
				t.Errorf("the upgrade finds no coverage naming 0002_unreleased.up.sql and the release %s; findings:%s", release, findingsOf(findings))
			case !row.refused && len(findings) > 0:
				t.Errorf("the upgrade finds:%s", findingsOf(findings))
			}
		})
	}
}
