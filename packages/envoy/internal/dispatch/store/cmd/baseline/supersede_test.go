package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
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
	release := repo.commit(set.without("0003_between.up.sql", supersedingFile))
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
	release := repo.commit(set.without("0003_between.up.sql", supersedingFile))
	from := repo.commit(set)
	repo.setMain(from)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: from, release: release, cut: 4, version: cutVersion})
	if err != nil {
		t.Fatal(err)
	}
	files := set.with(crafted{baselineName(cutVersion): text})
	entry := supersedecases.Entry{
		NoRowsReason: "The pair only inserts its own fixture rows.",
		Objects:      []supersedecases.Object{{Name: "public.pair_rows.legacy", RemoveSQL: "alter table pair_rows drop column if exists legacy", Reason: "No head statement reads or writes this nullable column."}},
		Sequences:    []supersedecases.Sequence{{Name: "public.pair_seq", Table: "public.pair_rows", Column: "id", Reason: "L draws one unused value before N writes its row."}},
	}
	head := headSet{
		migrations: files.load(t),
		migrate: func(ctx context.Context, opened *store.Store) error {
			return opened.MigrateSetWithAppliedTexts(ctx, files.fs(), files.appliedTexts(t))
		},
		supersedes: map[string]supersedecases.Entry{supersedingFile: entry},
	}
	baseline := migration(t, head.migrations, baselineName(cutVersion))
	var stdout, stderr bytes.Buffer
	code := runProve([]string{"--database-url", server, "--repo", repo.dir}, &stdout, &stderr, func() (headSet, error) { return head, nil })
	t.Logf("prove exited %d\n%s%s", code, stdout.String(), stderr.String())
	if code != exitDone || !strings.Contains(stdout.String(), "every check holds") {
		t.Fatalf("prove of the superseded pair failed: %s%s", stdout.String(), stderr.String())
	}
	released := migrated(t, server, set.without("0003_between.up.sql", supersedingFile))
	c0, err := readVersionRows(ctx, released.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, released.url, files); err != nil {
		t.Fatal(err)
	}
	fresh1, fresh2 := migrated(t, server, files), migrated(t, server, files)
	upgrade := func(t *testing.T, changed scratchDatabase, allowances map[string]supersedecases.Entry) []finding {
		t.Helper()
		findings := compareUpgrade(ctx, &testLog{t: t}, changed.url, c0, nil, fresh1.url, fresh2.url, set.load(t), baseline, head.migrations, allowances)
		t.Logf("upgrade findings:%s", findingsOf(findings))
		return findings
	}
	t.Run("an unlisted object fails", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		execOn(t, changed.url, "alter table pair_rows add column unlisted text")
		findings := upgrade(t, changed, head.supersedes)
		if !hasFinding(findings, "schema", "unlisted") {
			t.Fatalf("unlisted retained column was accepted:%s", findingsOf(findings))
		}
	})

	t.Run("a missing listed removal fails", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		findings := upgrade(t, changed, map[string]supersedecases.Entry{supersedingFile: {Sequences: entry.Sequences}})
		if !hasFinding(findings, "schema", "legacy") {
			t.Fatalf("unremoved retained column was accepted:%s", findingsOf(findings))
		}
	})

	t.Run("listed losses do not hide upgrade row differences", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		execOn(t, changed.url, "delete from pair_rows where label = 'seed'")
		allowed := entry
		allowed.Losses = []supersedecases.Loss{{Table: "public.pair_rows", Where: "label = 'seed'", Reason: "A comparison-only accidental loss allowance must not apply to upgrades."}}
		findings := upgrade(t, changed, map[string]supersedecases.Entry{supersedingFile: allowed})
		if !hasFinding(findings, "rows", "pair_rows") {
			t.Fatalf("a listed loss hid an upgrade row difference:%s", findingsOf(findings))
		}
	})

	t.Run("an undeclared cell still differs", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		execOn(t, changed.url, "update pair_rows set label = 'wrong' where label = 'seed'")
		if findings := upgrade(t, changed, head.supersedes); !hasFinding(findings, "rows", "pair_rows") {
			t.Fatalf("masking sequence values hid an undeclared cell difference:%s", findingsOf(findings))
		}
	})

	t.Run("a listed sequence below a stored number fails", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		execOn(t, changed.url, "select setval('pair_seq', 1, true)")
		if findings := upgrade(t, changed, head.supersedes); !hasFinding(findings, "normalization", "pair_seq") {
			t.Fatalf("a listed sequence below its stored numbers was accepted:%s", findingsOf(findings))
		}
	})

	t.Run("an unlisted sequence state still differs", func(t *testing.T) {
		changed := copyDatabase(t, server, released)
		first, second := copyDatabase(t, server, fresh1), copyDatabase(t, server, fresh2)
		for _, database := range []scratchDatabase{changed, first, second} {
			execOn(t, database.url, "create sequence exact_seq")
		}
		execOn(t, changed.url, "select nextval('exact_seq')")
		findings := compareUpgrade(ctx, &testLog{t: t}, changed.url, c0, nil, first.url, second.url, set.load(t), baseline, head.migrations, head.supersedes)
		if !hasFinding(findings, "sequences", "exact_seq") {
			t.Fatalf("an unlisted sequence state was accepted:%s", findingsOf(findings))
		}
	})
}
