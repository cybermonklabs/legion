package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	supersededFile  = "0002_old.up.sql"
	supersedingFile = "0004_new.up.sql"
)

func supersededBaselineSet() crafted {
	old := "alter table pair_rows add column legacy text;\nselect nextval('pair_seq');\n"
	return crafted{
		"0001_rows.up.sql": "create sequence pair_seq;\n" +
			"create table pair_rows (id bigint primary key default nextval('pair_seq'), label text not null);\n" +
			"insert into pair_rows (label) values ('seed');\n",
		supersededFile:        old,
		"0003_between.up.sql": "select 1;\n",
		supersedingFile: "-- pgmigrate:supersedes " + supersededFile + " sha256:" + pgmigrate.Checksum([]byte(old)) + "\n" +
			"insert into pair_rows (label) values ('new');\n",
	}
}

func TestTheBaselineCutRecordsASupersededPairAndProvesItsHistory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	set := supersededBaselineSet()
	repo := newScratchRepo(t)
	release := repo.commit(set)
	from := repo.commit(set)
	repo.setMain(from)
	out := filepath.Join(t.TempDir(), "baseline.sql")
	if code, _, _ := runCommand(t, cutArgs(server, repo.dir, from, release, 4, cutVersion, out)...); code != exitDone {
		t.Fatalf("cut after N exited %d; want %d", code, exitDone)
	}
	text, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	files := set.with(crafted{baselineName(cutVersion): string(text)})
	loaded := files.load(t)
	baseline := migration(t, loaded, baselineName(cutVersion))
	old := migration(t, loaded, supersededFile)
	new := migration(t, loaded, supersedingFile)
	want := pgmigrate.Covered{Version: 2, Identity: old.RecordedIdentity(), Applied: new.AppliedChecksum()}
	var got pgmigrate.Covered
	for _, covered := range baseline.Baseline.Covers {
		if covered.Version == 2 {
			got = covered
		}
	}
	if got != want {
		t.Fatalf("cut records L as %s; want %s", got.Line(), want.Line())
	}
	ordinary, built := migrated(t, server, set), migrated(t, server, files)
	if findings := compareHistoryVersions(ctx, &testLog{t: t}, ordinary.url, built.url, baseline); len(findings) != 0 {
		t.Fatalf("cut and ordinary run record different version rows:%s", findingsOf(findings))
	}
	p := &proof{log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir()}
	if findings, err := p.history(ctx, baseline); err != nil || len(findings) != 0 {
		t.Fatalf("history of the superseded pair: %v%s", err, findingsOf(findings))
	}

	t.Run("a cut between L and N writes nothing", func(t *testing.T) {
		refused := filepath.Join(t.TempDir(), "refused.sql")
		code, _, stderr := runCommand(t, cutArgs(server, repo.dir, from, release, 3, cutVersion, refused)...)
		if code != exitNoAnswer || !strings.Contains(stderr, supersededFile) || !strings.Contains(stderr, supersedingFile) {
			t.Fatalf("cut between L and N exited %d: %s; want refusal naming both files", code, stderr)
		}
		if _, err := os.Stat(refused); !os.IsNotExist(err) {
			t.Fatalf("refused cut wrote its output: %v", err)
		}
	})

	t.Run("L's own applied text fails history", func(t *testing.T) {
		wrong := strings.Replace(string(text), want.Line(), pgmigrate.CoveredRecord(old).Line(), 1)
		if wrong == string(text) {
			t.Fatal("control did not change L's applied text")
		}
		wrongBaseline := migration(t, set.with(crafted{baseline.Name: wrong}).load(t), baseline.Name)
		control := &proof{log: &testLog{t: t}, server: server, repo: repo.dir, scratch: t.TempDir(), sources: p.sources}
		findings, err := control.history(ctx, wrongBaseline)
		if err != nil {
			t.Fatal(err)
		}
		if !hasFinding(findings, "coverage", supersededFile) || !hasFinding(findings, "versions", "version 2", "applied_checksum") {
			t.Fatalf("wrong L text was not found by coverage and history:%s", findingsOf(findings))
		}
	})
}

func TestTheBaselineUpgradeAllowsOnlyListedSupersededObjectsAndSequences(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	set := supersededBaselineSet()
	repo := newScratchRepo(t)
	neither := repo.commit(set.without(supersededFile, "0003_between.up.sql", supersedingFile))
	from := repo.commit(set)
	repo.setMain(from)
	for _, tc := range []struct {
		name, release string
	}{{"release holds N", from}, {"release holds neither file", neither}} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: tc.release, cut: 4, version: cutVersion})
			if err != nil {
				t.Fatal(err)
			}
			files := set.with(crafted{baselineName(cutVersion): text})
			head := headSet{
				migrations: files.load(t),
				migrate: func(ctx context.Context, opened *store.Store) error {
					return opened.MigrateSetWithAppliedTexts(ctx, files.fs(), files.appliedTexts(t))
				},
			}
			var stdout, stderr bytes.Buffer
			code := runProve([]string{"--database-url", server, "--repo", repo.dir}, &stdout, &stderr, func() (headSet, error) { return head, nil })
			if code != exitDone || !strings.Contains(stdout.String(), "every check holds") {
				t.Fatalf("proof without allowances exited %d: %s%s", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestAnLOnlyReleaseUpgradesToABaselineCoveringN(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	set := supersededBaselineSet()
	repo := newScratchRepo(t)
	from := repo.commit(set)
	repo.setMain(from)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: from, cut: 4, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := set.with(crafted{baselineName(cutVersion): text})
	released := migrated(t, server, set.without("0003_between.up.sql", supersedingFile))
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, released.url, files); err != nil {
		t.Fatal(err)
	}
	conn, err := connect(ctx, released.url)
	if err != nil {
		t.Fatal(err)
	}
	var columns, rows, versions []string
	var last int64
	var called bool
	if err := conn.QueryRow(ctx, "select array_agg(attname::text order by attnum) from pg_attribute where attrelid = 'pair_rows'::regclass and attnum > 0 and not attisdropped").Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select array_agg(id::text || ':' || label || ':' || coalesce(legacy, 'NULL') order by id) from pair_rows").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select last_value, is_called from pair_seq").Scan(&last, &called); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "select array_agg(version::text order by version) from schema_migrations").Scan(&versions); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	if !slices.Equal(columns, []string{"id", "label", "legacy"}) || !slices.Equal(rows, []string{"1:seed:NULL", "3:new:NULL"}) ||
		last != 3 || !called || !slices.Equal(versions, []string{"1", "2", "3", "4", "20261210000000"}) {
		t.Fatalf("L-only upgrade: columns=%v rows=%v sequence=(%d,%t) versions=%v", columns, rows, last, called, versions)
	}
	baseline := migration(t, files.load(t), baselineName(cutVersion))
	if findings := compareUpgradeVersions(ctx, &testLog{t: t}, released.url, c0, files.load(t)); len(findings) != 0 {
		t.Fatalf("L-only upgrade changed its old records or omitted N or the baseline:%s", findingsOf(findings))
	}
	fresh1, fresh2 := migrated(t, server, files), migrated(t, server, files)
	records, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{supersedingFile, baseline.Name} {
		m := migration(t, files.load(t), name)
		for _, want := range recordCells(m.RecordedIdentity(), m.AppliedChecksum()) {
			got, ok := records.cell(strconv.Itoa(m.Version), want[0])
			if !ok || got == nil || *got != want[1] {
				t.Fatalf("L-only upgrade version %d %s = %s, want %q", m.Version, want[0], cellText(got), want[1])
			}
		}
	}
	execOn(t, released.url, "alter table pair_rows add column unlisted text")
	covered := map[string]supersedecases.Entry{supersedingFile: {Objects: []supersedecases.Object{{Name: "column public.pair_rows.legacy",
		RemoveSQL: "alter table pair_rows drop column if exists legacy", Reason: "The head uses neither this nullable column nor its value."}}}}
	findings := compareUpgrade(ctx, &testLog{t: t}, released.url, c0, nil, fresh1.url, fresh2.url, set.load(t), baseline, files.load(t), covered, nil)
	if !hasFinding(findings, "schema", "unlisted") || !hasFinding(findings, "schema", "legacy") {
		t.Fatalf("the crafted L-only upgrade accepted an extra object or hid its leftover:%s", findingsOf(findings))
	}
}

func TestTheBaselineUpgradeAcceptsOnlyExactPostCutDifferences(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	const oldName, newName = "0003_old.up.sql", "20261211000000_new.up.sql"
	const oldSQL = "alter table pair_rows add column legacy text;\n" +
		"delete from lost_rows where id = 1;\nupdate lost_rows set payload = null where id = 2;\nselect nextval('pair_seq');\n"
	setup := crafted{"0001_rows.up.sql": "create sequence pair_seq;\n" +
		"create table pair_rows(id bigint primary key default nextval('pair_seq'), label text not null, at timestamptz not null default now());\n" +
		"insert into pair_rows(label) values ('seed');\n" +
		"create table pair_refs(number bigint primary key, label text not null);\n" +
		"create table seed_refs(number bigint primary key, label text not null);\ninsert into seed_refs select id, label from pair_rows;\n" +
		"create table lost_rows(id integer primary key, payload text, at timestamptz not null default now());\n" +
		"insert into lost_rows(id, payload) values (1, 'lost'), (2, 'before'), (3, 'control');\n"}
	source := setup.with(crafted{oldName: oldSQL})
	set := source.with(crafted{newName: "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + "\n" +
		"insert into pair_rows(label) values ('new');\n" +
		"insert into pair_refs(number, label) select id, label from pair_rows where label = 'new';\n"})
	repo := newScratchRepo(t)
	withoutL := repo.commit(setup)
	withL := repo.commit(source)
	repo.setMain(withL)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: withL, release: withL, cut: 1, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := set.with(crafted{baselineName(cutVersion): text})
	head := files.load(t)
	baseline := migration(t, head, baselineName(cutVersion))
	entry := func() supersedecases.Entry {
		return supersedecases.Entry{
			Objects: []supersedecases.Object{{Name: "column public.pair_rows.legacy", RemoveSQL: "alter table pair_rows drop column if exists legacy", Reason: "The head uses neither this nullable column nor its value."}},
			Baseline: supersedecases.Baseline{
				Rows: []supersedecases.RowDifference{
					{Schema: "public", Table: "lost_rows", Key: []string{"1"}, Reason: "L deleted this row by mistake and no source can restore it.",
						Applied: supersedecases.RowState{},
						Skipped: supersedecases.RowState{Present: true, Values: map[string]*string{"payload": new("lost")}}},
					{Schema: "public", Table: "lost_rows", Key: []string{"2"}, Reason: "L erased this value by mistake and no source can restore it.",
						Applied: supersedecases.RowState{Present: true, Values: map[string]*string{"payload": nil}},
						Skipped: supersedecases.RowState{Present: true, Values: map[string]*string{"payload": new("before")}}},
				},
				Sequences: []supersedecases.SequenceDifference{{Name: "public.pair_seq", Reason: "L drew one unused number.",
					Applied: supersedecases.SequenceState{LastValue: 3, IsCalled: true}, Skipped: supersedecases.SequenceState{LastValue: 2, IsCalled: true},
					Columns: []supersedecases.SequenceColumn{{Schema: "public", Table: "pair_rows", Column: "id"}, {Schema: "public", Table: "pair_refs", Column: "number"}, {Schema: "public", Table: "seed_refs", Column: "number"}}}},
			},
		}
	}
	released := migrated(t, server, source)
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	releaseCatalog, err := readUpgradeCatalog(ctx, released.url)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, released.url, files); err != nil {
		t.Fatal(err)
	}
	fresh1, fresh2 := migrated(t, server, files), migrated(t, server, files)
	upgrade := func(t *testing.T, allowed supersedecases.Entry, change func(scratchDatabase, scratchDatabase, scratchDatabase)) []finding {
		t.Helper()
		c, first, second := copyDatabase(t, server, released), copyDatabase(t, server, fresh1), copyDatabase(t, server, fresh2)
		if change != nil {
			change(c, first, second)
		}
		return compareUpgrade(ctx, &testLog{t: t}, c.url, c0, nil, first.url, second.url, source.load(t), baseline, head, map[string]supersedecases.Entry{newName: allowed}, releaseCatalog)
	}
	t.Run("only named differences", func(t *testing.T) {
		if findings := upgrade(t, entry(), nil); len(findings) != 0 {
			t.Fatalf("the exact post-cut list failed:%s", findingsOf(findings))
		}
		proofHead := headSet{
			migrations: head,
			migrate: func(ctx context.Context, opened *store.Store) error {
				return opened.MigrateSetWithAppliedTexts(ctx, files.fs(), files.appliedTexts(t))
			},
			supersedes: map[string]supersedecases.Entry{newName: entry()},
		}
		var stdout, stderr bytes.Buffer
		code := runProve([]string{"--database-url", server, "--repo", repo.dir}, &stdout, &stderr, func() (headSet, error) { return proofHead, nil })
		if code != exitDone {
			t.Fatalf("proof with exact post-cut declarations exited %d: %s%s", code, stdout.String(), stderr.String())
		}
	})
	for _, tc := range []struct {
		name, check, object string
		edit                func(*supersedecases.Entry)
	}{
		{"leftover omitted", "schema", "legacy", func(e *supersedecases.Entry) { e.Objects = nil }},
		{"lost row omitted", "rows", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows = e.Baseline.Rows[1:] }},
		{"lost value omitted", "rows", "payload", func(e *supersedecases.Entry) { e.Baseline.Rows = e.Baseline.Rows[:1] }},
		{"sequence position omitted", "sequences", "pair_seq", func(e *supersedecases.Entry) { e.Baseline.Sequences = nil }},
		{"number column omitted", "rows", "pair_rows", func(e *supersedecases.Entry) { e.Baseline.Sequences[0].Columns = nil }},
		{"another number column omitted", "rows", "pair_refs", func(e *supersedecases.Entry) { e.Baseline.Sequences[0].Columns = e.Baseline.Sequences[0].Columns[:1] }},
		{"duplicate sequence", "normalization", "pair_seq", func(e *supersedecases.Entry) {
			e.Baseline.Sequences = append(e.Baseline.Sequences, e.Baseline.Sequences[0])
		}},
		{"duplicate number column", "normalization", "pair_rows", func(e *supersedecases.Entry) {
			e.Baseline.Sequences[0].Columns = append(e.Baseline.Sequences[0].Columns, e.Baseline.Sequences[0].Columns[0])
		}},
		{"wrong skipped value", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows[0].Skipped.Values["payload"] = new("wrong") }},
		{"wrong applied value", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows[1].Applied.Values["payload"] = new("wrong") }},
		{"wrong applied position", "normalization", "pair_seq", func(e *supersedecases.Entry) { e.Baseline.Sequences[0].Applied.LastValue = 4 }},
		{"wrong skipped position", "normalization", "pair_seq", func(e *supersedecases.Entry) { e.Baseline.Sequences[0].Skipped.LastValue = 1 }},
		{"wrong is called", "normalization", "pair_seq", func(e *supersedecases.Entry) { e.Baseline.Sequences[0].Applied.IsCalled = false }},
		{"unused row", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows[0].Key = []string{"99"} }},
		{"unchanged stated value", "normalization", "lost_rows", func(e *supersedecases.Entry) {
			e.Baseline.Rows[1].Key = []string{"3"}
			e.Baseline.Rows[1].Applied.Values["payload"], e.Baseline.Rows[1].Skipped.Values["payload"] = new("control"), new("control")
		}},
		{"duplicate lost row", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows = append(e.Baseline.Rows, e.Baseline.Rows[0]) }},
		{"absent row leaves stable payload unstated", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows[0].Skipped.Values = nil }},
		{"varying cell is not an exact scalar allowance", "normalization", "lost_rows", func(e *supersedecases.Entry) { e.Baseline.Rows[0].Skipped.Values["at"] = new("2000-01-01") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed := entry()
			tc.edit(&allowed)
			if findings := upgrade(t, allowed, nil); !hasFinding(findings, tc.check, tc.object) {
				t.Fatalf("invalid declaration was accepted or failed for another reason:%s", findingsOf(findings))
			}
		})
	}
	for _, tc := range []struct {
		name, check, object string
		change              func(scratchDatabase, scratchDatabase, scratchDatabase)
	}{
		{"ordinary payload with masked key", "rows", "pair_rows", func(c, _, _ scratchDatabase) {
			execOn(t, c.url, "update pair_rows set label = 'wrong' where label = 'new'")
		}},
		{"number exceeds declared position", "normalization", "pair_seq", func(c, _, _ scratchDatabase) { execOn(t, c.url, "update pair_rows set id = 4 where label = 'new'") }},
		{"unchanged number column still obeys the bound", "normalization", "pair_seq", func(c, _, _ scratchDatabase) { execOn(t, c.url, "update seed_refs set number = 4") }},
		{"another lost row is not allowed", "rows", "lost_rows", func(c, _, _ scratchDatabase) { execOn(t, c.url, "delete from lost_rows where id = 3") }},
		{"another object is not allowed", "schema", "unlisted", func(c, _, _ scratchDatabase) { execOn(t, c.url, "alter table pair_rows add column unlisted text") }},
		{"upgraded varying value fails its kind", "assertion", "pair_rows.at", func(c, _, _ scratchDatabase) {
			execOn(t, c.url, "update pair_rows set at = '2000-01-01' where label = 'new'")
		}},
		{"fresh varying value fails its kind", "assertion", "pair_rows.at", func(_, first, _ scratchDatabase) {
			execOn(t, first.url, "update pair_rows set at = '2000-01-01' where label = 'new'")
		}},
		{"lost row varying value fails its kind", "assertion", "lost_rows.at", func(_, first, _ scratchDatabase) {
			execOn(t, first.url, "update lost_rows set at = '2000-01-01' where id = 1")
		}},
		{"declared sequence has no actual difference", "normalization", "pair_seq", func(c, _, _ scratchDatabase) {
			execOn(t, c.url, "update pair_rows set id = 2 where label = 'new'; select setval('pair_seq', 2, true)")
		}},
		{"listed leftover is absent on both sides", "normalization", "legacy", func(c, _, _ scratchDatabase) { execOn(t, c.url, "alter table pair_rows drop column legacy") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if findings := upgrade(t, entry(), tc.change); !hasFinding(findings, tc.check, tc.object) {
				t.Fatalf("unlisted or wrong fact was accepted or failed for another reason:%s", findingsOf(findings))
			}
		})
	}
	t.Run("equal stated sequence positions are unused", func(t *testing.T) {
		allowed := entry()
		allowed.Baseline.Sequences[0].Applied = allowed.Baseline.Sequences[0].Skipped
		findings := upgrade(t, allowed, func(c, _, _ scratchDatabase) {
			execOn(t, c.url, "update pair_rows set id = 2 where label = 'new'; update pair_refs set number = 2; select setval('pair_seq', 2, true)")
		})
		if !hasFinding(findings, "normalization", "pair_seq") {
			t.Fatalf("an unused sequence declaration was accepted:%s", findingsOf(findings))
		}
	})
	t.Run("equal positions with shifted stored numbers", func(t *testing.T) {
		allowed := entry()
		allowed.Baseline.Sequences[0].Skipped = allowed.Baseline.Sequences[0].Applied
		findings := upgrade(t, allowed, func(_, first, _ scratchDatabase) {
			execOn(t, first.url, "select setval('pair_seq', 3, true)")
		})
		if len(findings) != 0 {
			t.Fatalf("equal positions hid an actual stored number difference:%s", findingsOf(findings))
		}
	})
	t.Run("unlisted sequence state still differs", func(t *testing.T) {
		findings := upgrade(t, entry(), func(c, first, second scratchDatabase) {
			for _, database := range []scratchDatabase{c, first, second} {
				execOn(t, database.url, "create sequence exact_seq")
			}
			execOn(t, c.url, "select nextval('exact_seq')")
		})
		if !hasFinding(findings, "sequences", "exact_seq") {
			t.Fatalf("an unlisted sequence state was accepted:%s", findingsOf(findings))
		}
	})
	t.Run("proof without L ignores the list", func(t *testing.T) {
		release := migrated(t, server, setup)
		before, err := readVersionRows(ctx, release.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := migrateWithTexts(t, release.url, files); err != nil {
			t.Fatal(err)
		}
		first, second := copyDatabase(t, server, fresh1), copyDatabase(t, server, fresh2)
		findings := compareUpgrade(ctx, &testLog{t: t}, release.url, before, nil, first.url, second.url, source.load(t), baseline, head, map[string]supersedecases.Entry{newName: entry()}, nil)
		if len(findings) != 0 {
			t.Fatalf("a release without L used L's declarations:%s", findingsOf(findings))
		}
		withoutLFiles := files.with(crafted{baselineName(cutVersion): strings.Replace(text, "-- pgmigrate:release "+withL, "-- pgmigrate:release "+withoutL, 1)})
		withoutLHead := headSet{
			migrations: withoutLFiles.load(t),
			migrate: func(ctx context.Context, opened *store.Store) error {
				return opened.MigrateSetWithAppliedTexts(ctx, withoutLFiles.fs(), withoutLFiles.appliedTexts(t))
			},
			supersedes: map[string]supersedecases.Entry{newName: entry()},
		}
		var stdout, stderr bytes.Buffer
		code := runProve([]string{"--database-url", server, "--repo", repo.dir}, &stdout, &stderr, func() (headSet, error) { return withoutLHead, nil })
		if code != exitDone {
			t.Fatalf("proof whose pinned release lacks L exited %d: %s%s", code, stdout.String(), stderr.String())
		}
	})
}

func TestTheBaselineUpgradeCombinesOnlyDisjointLostCells(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	const firstOld, secondOld = "0002_first_loss.up.sql", "0003_second_loss.up.sql"
	const firstNew, secondNew = "20261211000000_first_repair.up.sql", "20261212000000_second_repair.up.sql"
	const firstSQL = "update lost_cells set first_value = null where id = 1;\n"
	const secondSQL = "update lost_cells set second_value = null where id = 1;\n"
	setup := crafted{"0001_rows.up.sql": "create table lost_cells(id integer primary key, first_value text, second_value text, payload text not null);\n" +
		"insert into lost_cells values (1, 'first', 'second', 'control');\n"}
	source := setup.with(crafted{firstOld: firstSQL, secondOld: secondSQL})
	set := source.with(crafted{
		firstNew:  "-- pgmigrate:supersedes " + firstOld + " sha256:" + pgmigrate.Checksum([]byte(firstSQL)) + "\nselect 1;\n",
		secondNew: "-- pgmigrate:supersedes " + secondOld + " sha256:" + pgmigrate.Checksum([]byte(secondSQL)) + "\nselect 1;\n",
	})
	repo := newScratchRepo(t)
	from := repo.commit(source)
	repo.setMain(from)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: from, cut: 1, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := set.with(crafted{baselineName(cutVersion): text})
	head := files.load(t)
	baseline := migration(t, head, baselineName(cutVersion))
	released := migrated(t, server, source)
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, released.url, files); err != nil {
		t.Fatal(err)
	}
	fresh1, fresh2 := migrated(t, server, files), migrated(t, server, files)
	entry := func(name, value string) supersedecases.Entry {
		return supersedecases.Entry{Baseline: supersedecases.Baseline{Rows: []supersedecases.RowDifference{
			{Schema: "public", Table: "lost_cells", Key: []string{"1"}, Reason: "L erased this value by mistake and no source can restore it.",
				Applied: supersedecases.RowState{Present: true, Values: map[string]*string{name: nil}},
				Skipped: supersedecases.RowState{Present: true, Values: map[string]*string{name: new(value)}}},
		}}}
	}
	upgrade := func(t *testing.T, allowed map[string]supersedecases.Entry, change func(scratchDatabase)) []finding {
		t.Helper()
		c, first, second := copyDatabase(t, server, released), copyDatabase(t, server, fresh1), copyDatabase(t, server, fresh2)
		if change != nil {
			change(c)
		}
		return compareUpgrade(ctx, &testLog{t: t}, c.url, c0, nil, first.url, second.url, source.load(t), baseline, head, allowed, nil)
	}
	t.Run("disjoint cells from two superseders", func(t *testing.T) {
		allowed := map[string]supersedecases.Entry{firstNew: entry("first_value", "first"), secondNew: entry("second_value", "second")}
		if findings := upgrade(t, allowed, nil); len(findings) != 0 {
			t.Fatalf("disjoint exact values in one row were refused:%s", findingsOf(findings))
		}
	})
	t.Run("repeated cell across superseders", func(t *testing.T) {
		allowed := map[string]supersedecases.Entry{firstNew: entry("first_value", "first"), secondNew: entry("first_value", "first")}
		if findings := upgrade(t, allowed, nil); !hasFinding(findings, "normalization", "duplicate", "lost_cells", "first_value") {
			t.Fatalf("a repeated cell was accepted or failed for another reason:%s", findingsOf(findings))
		}
	})
	t.Run("repeated cell within one superseder", func(t *testing.T) {
		first := entry("first_value", "first")
		first.Baseline.Rows = append(first.Baseline.Rows, first.Baseline.Rows[0])
		allowed := map[string]supersedecases.Entry{firstNew: first, secondNew: entry("second_value", "second")}
		if findings := upgrade(t, allowed, nil); !hasFinding(findings, "normalization", "duplicate", "lost_cells", "first_value") {
			t.Fatalf("a repeated cell was accepted or failed for another reason:%s", findingsOf(findings))
		}
	})
	for _, tc := range []struct {
		name, superseder string
	}{{"absent row before cell", firstNew}, {"absent row after cell", secondNew}} {
		t.Run(tc.name, func(t *testing.T) {
			allowed := map[string]supersedecases.Entry{firstNew: entry("first_value", "first"), secondNew: entry("second_value", "second")}
			allowed[tc.superseder] = supersedecases.Entry{Baseline: supersedecases.Baseline{Rows: []supersedecases.RowDifference{
				{Schema: "public", Table: "lost_cells", Key: []string{"1"}, Reason: "L deleted this row by mistake and no source can restore it.",
					Applied: supersedecases.RowState{},
					Skipped: supersedecases.RowState{Present: true, Values: map[string]*string{
						"first_value": new("first"), "second_value": new("second"), "payload": new("control"),
					}}},
			}}}
			var change func(scratchDatabase)
			if tc.superseder == firstNew {
				change = func(c scratchDatabase) { execOn(t, c.url, "delete from lost_cells where id = 1") }
			}
			findings := upgrade(t, allowed, change)
			if !hasFinding(findings, "normalization", "duplicate", "lost_cells") {
				t.Fatalf("an absent row and a value in that row were accepted or failed for another reason:%s", findingsOf(findings))
			}
		})
	}
	t.Run("unlisted cell still differs", func(t *testing.T) {
		allowed := map[string]supersedecases.Entry{firstNew: entry("first_value", "first"), secondNew: entry("second_value", "second")}
		findings := upgrade(t, allowed, func(c scratchDatabase) { execOn(t, c.url, "update lost_cells set payload = 'wrong' where id = 1") })
		if !hasFinding(findings, "rows", "lost_cells", "payload") {
			t.Fatalf("disjoint declarations hid an unlisted value:%s", findingsOf(findings))
		}
	})
}

func TestTheBaselineUpgradeRemovesEachLinkedLeftoverBeforeItsOwner(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	const oldColumn, oldIndex = "0002_old_column.up.sql", "0003_old_index.up.sql"
	const newColumn, newIndex = "20261211000000_new_column.up.sql", "20261212000000_new_index.up.sql"
	setup := crafted{"0001_rows.up.sql": "create table linked_rows(id integer primary key, body text); insert into linked_rows values (1, 'seed');"}
	source := setup.with(crafted{
		oldColumn: "alter table linked_rows add column legacy text;",
		oldIndex:  "-- pgmigrate:non-transactional\ncreate index concurrently if not exists linked_legacy on linked_rows(legacy);",
	})
	repo := newScratchRepo(t)
	from := repo.commit(source)
	repo.setMain(from)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: from, cut: 1, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := source.with(crafted{
		newColumn:                "-- pgmigrate:supersedes " + oldColumn + " sha256:" + pgmigrate.Checksum([]byte(source[oldColumn])) + "\nselect 1;",
		newIndex:                 "-- pgmigrate:supersedes " + oldIndex + " sha256:" + pgmigrate.Checksum([]byte(source[oldIndex])) + "\nselect 1;",
		baselineName(cutVersion): text,
	})
	head := files.load(t)
	baseline := migration(t, head, baselineName(cutVersion))
	released := migrated(t, server, source)
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	releaseCatalog, err := readUpgradeCatalog(ctx, released.url)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, released.url, files); err != nil {
		t.Fatal(err)
	}
	fresh1, fresh2 := migrated(t, server, files), migrated(t, server, files)
	allowed := map[string]supersedecases.Entry{
		newColumn: {Objects: []supersedecases.Object{{Name: "column public.linked_rows.legacy", RemoveSQL: "alter table linked_rows drop column if exists legacy", Reason: "The head uses only id and body."}}},
		newIndex: {
			Objects: []supersedecases.Object{{Name: "index public.linked_legacy", RemoveSQL: "drop index if exists linked_legacy", Reason: "The non-unique index refuses no writes."}},
			Needs:   []supersedecases.Need{{Landed: oldIndex, Requires: oldColumn}},
		},
	}
	if findings := compareUpgrade(ctx, &testLog{t: t}, released.url, c0, nil, fresh1.url, fresh2.url, source.load(t), baseline, head, allowed, releaseCatalog); len(findings) != 0 {
		t.Fatalf("a linked column and its separately listed index were refused:%s", findingsOf(findings))
	}
}

func TestTheBaselineUpgradeKeepsAChildThatOnlyNAddsOnAnEmptyReleaseTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := testServer(t)
	const oldName = "0002_old.up.sql"
	const newName = "20261211000000_new.up.sql"
	const oldSQL = "create table legacy(id integer primary key, body text);"
	setup := crafted{"0001_rows.up.sql": "create table shared_rows(id integer primary key, body text); insert into shared_rows values (1, 'seed');"}
	source := setup.with(crafted{oldName: oldSQL})
	repo := newScratchRepo(t)
	from := repo.commit(source)
	repo.setMain(from)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: from, cut: 1, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := source.with(crafted{
		newName: "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + `
do $$begin
	if to_regclass('public.legacy') is not null then
		if not exists(select from legacy) then
			alter table legacy add column invented text;
		end if;
	end if;
end$$;`,
		baselineName(cutVersion): text,
	})
	released := migrated(t, server, source)
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	releaseCatalog, err := readUpgradeCatalog(ctx, released.url)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql string
		want      bool
	}{{"only release-owned children", "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + "\nselect 1;", false}, {"N adds a child on the empty release table", files[newName], true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := copyDatabase(t, server, released)
			candidate := files.with(crafted{newName: tc.sql})
			head := candidate.load(t)
			if err := migrateWithTexts(t, c.url, candidate); err != nil {
				t.Fatal(err)
			}
			fresh1, fresh2 := migrated(t, server, candidate), migrated(t, server, candidate)
			allowed := map[string]supersedecases.Entry{newName: {Objects: []supersedecases.Object{
				{Name: "relation public.legacy", RemoveSQL: "drop table if exists legacy", Reason: "The head uses only shared_rows."},
			}}}
			findings := compareUpgrade(ctx, &testLog{t: t}, c.url, c0, nil, fresh1.url, fresh2.url, source.load(t), migration(t, head, baselineName(cutVersion)), head, allowed, releaseCatalog)
			if tc.want {
				if !hasFinding(findings, "normalization", "relation public.legacy", "column public.legacy.invented", "release catalog") {
					t.Fatalf("normalization hid N's conditional child with L's listed table:%s", findingsOf(findings))
				}
			} else if len(findings) != 0 {
				t.Fatalf("normalization refused children that the release owned:%s", findingsOf(findings))
			}
		})
	}
}
