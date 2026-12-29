package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"
)

func TestTheCutReadsThePinnedSourcesAppliedTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server, password, given, err := pgdsn.WithoutPassword(testServer(t))
	if err != nil {
		t.Fatal(err)
	}
	if !given {
		password = os.Getenv("PGPASSWORD")
	}
	encodedPassword := strings.ReplaceAll(url.QueryEscape(password), "+", "%20")
	separator := "?"
	if _, query, present := strings.Cut(server, "?"); present {
		separator = "&"
		if query == "" || strings.HasSuffix(query, "&") {
			separator = ""
		}
	}
	bareServer := server
	server += separator + "password=" + encodedPassword
	stripped, extracted, supplied, err := pgdsn.WithoutPassword(server)
	if err != nil || !supplied || extracted != password ||
		(stripped != bareServer && stripped+"?" != bareServer && stripped+"&" != bareServer) {
		t.Fatal("the server query-password fixture does not preserve its password and connection")
	}
	const name = "0001_seed.up.sql"
	original := "create table pinned_seed (id integer primary key);\n"
	set := crafted{name: "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(original)) + "\n" + original}
	repo := newScratchRepo(t)
	first := repo.commit(set)
	if err := writeFixtureModule(repo.dir, false); err != nil {
		t.Fatal(err)
	}
	second := repo.commit(set)
	if err := moveFixtureModuleToRoot(repo.dir); err != nil {
		t.Fatal(err)
	}
	inRoot := repo.commit(set)
	repo.setMain(inRoot)
	want := []string{pgmigrate.Checksum([]byte(original)), pgmigrate.Checksum([]byte(set[name])), pgmigrate.Checksum([]byte(set[name]))}
	for i, commit := range []string{first, second, inRoot} {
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
		for _, key := range []string{"password", " pass%77ord "} {
			database := testDatabase(t, server)
			bare, _, _, err := pgdsn.WithoutPassword(database.URL())
			if err != nil {
				t.Fatal(err)
			}
			separator := "?"
			if _, query, present := strings.Cut(bare, "?"); present {
				separator = "&"
				if query == "" || strings.HasSuffix(query, "&") {
					separator = ""
				}
			}
			queryURL := bare + separator + key + "=" + encodedPassword
			stripped, extracted, supplied, err := pgdsn.WithoutPassword(queryURL)
			if err != nil || !supplied || extracted != password ||
				(stripped != bare && stripped+"?" != bare && stripped+"&" != bare) {
				t.Fatal("the driver query-password fixture does not preserve its password and connection")
			}
			if err := runDriver(ctx, driver, queryURL); err != nil {
				t.Fatal(err)
			}
			rows, err := readVersionRows(ctx, database.URL(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if applied, ok := rows.cell("1", "applied_checksum"); !ok || applied == nil || *applied != texts[1] {
				t.Fatalf("the source runner's row differs from its metadata: %v", applied)
			}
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

func TestALaterCutKeepsAnOlderBaselinesRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := testServer(t)
	const seed, olderVersion, laterCut = "0001_seed.up.sql", 20261201000000, 2
	original := "create table pinned_seed (id integer primary key);\n"
	recorded := pgmigrate.Checksum([]byte(original))
	repo := newScratchRepo(t)
	first := repo.commit(crafted{seed: original})
	repo.setMain(first)
	older, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: first, release: first, cut: 1, version: olderVersion})
	if err != nil {
		t.Fatal(err)
	}

	set := crafted{
		seed:                       "-- replaces: " + seed + " sha256:" + recorded + "\n" + original,
		baselineName(olderVersion): older,
		"0002_later.up.sql":        "create table later_tbl (id integer primary key);\n",
	}
	if err := writeFixtureModule(repo.dir, false); err != nil {
		t.Fatal(err)
	}
	second := repo.commit(set)
	repo.setMain(second)
	newer, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: second, release: first, cut: laterCut, version: cutVersion})
	if err != nil {
		t.Fatalf("the cut over an older baseline one of whose files was edited: %v", err)
	}
	covers := migration(t, set.with(crafted{baselineName(cutVersion): newer}).load(t), baselineName(cutVersion)).Baseline.Covers
	want := pgmigrate.Covered{Version: 1, Identity: pgmigrate.Identity{Name: seed, Checksum: recorded}, Applied: recorded}
	if len(covers) != 2 || covers[0] != want || covers[1].Version != laterCut {
		t.Errorf("the later baseline covers %v; want %s, as the older one pins it, and version %d", covers, want.Line(), laterCut)
	}
}
