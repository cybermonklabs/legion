package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testcheckout"
)

func craftedHead(t *testing.T, set crafted) func() (headSet, error) {
	return func() (headSet, error) {
		migrations, err := pgmigrate.Load(set.fs(), "migrations")
		if err != nil {
			return headSet{}, err
		}
		files := set.fs()
		return headSet{migrations: migrations, migrate: func(ctx context.Context, opened *store.Store) error {
			return migrateSet(ctx, opened, files, nil)
		}}, nil
	}
}

func TestAnInterruptedRunDropsItsDatabasesAndNamesOneThatStays(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	interrupted, stop := context.WithCancel(t.Context())
	scratch, err := testdb.CreateScratch(interrupted, server, "template0", "baseline_interrupted")
	if err != nil {
		t.Fatal(err)
	}
	stop()
	var log strings.Builder
	dropScratch(interrupted, verdicts{&log}, "postgres://nobody@127.0.0.1:1/unreached?sslmode=disable", scratch)
	if !strings.Contains(log.String(), scratch.Name) {
		t.Errorf("a drop that fails prints %q; want the name of the database", log.String())
	}
	log.Reset()
	dropScratch(interrupted, &log, server, scratch)
	conn, err := testdb.Connect(t.Context(), urlFlag, server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var left bool
	if err := conn.QueryRow(t.Context(), "select exists (select from pg_database where datname = $1)", scratch.Name).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left || log.Len() > 0 {
		t.Errorf("the database is left: %v, and the drop prints %q", left, log.String())
	}
}

func TestTheProveRefusesItsInputs(t *testing.T) {
	t.Parallel()
	repo := newScratchRepo(t)
	set := crafted{"0001_a.up.sql": "create table a (id integer primary key);\n"}
	onMain := repo.commit(set)
	repo.setMain(onMain)
	side := repo.sideCommit(onMain, set)
	// The proof refuses both inputs before it connects, so the server is never reached.
	args := []string{"--database-url", "postgres://prove@127.0.0.1:1/unreached", "--repo", repo.dir}
	prove := func(t *testing.T, set crafted) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runProve(t.Context(), args, &stdout, &stderr, craftedHead(t, set))
		t.Logf("baseline prove exited %d\nstdout:\n%sstderr:\n%s", code, stdout.String(), stderr.String())
		return code, stdout.String() + stderr.String()
	}

	if code, out := prove(t, set); code != exitFinding || !strings.Contains(out, "nothing was compared") {
		t.Errorf("a proof of a set with no baseline exited %d; want %d, saying nothing was compared", code, exitFinding)
	}

	loaded, err := pgmigrate.Load(set.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseline := pgmigrate.Baseline{From: side, Release: onMain, Covers: []pgmigrate.Covered{pgmigrate.CoveredRecord(loaded[0])}}.Header() +
		"create table a (id integer primary key);\n"
	withSide := set.with(crafted{"0002_baseline.up.sql": baseline})
	if code, out := prove(t, withSide); code != exitNoAnswer || !strings.Contains(out, side) || !strings.Contains(out, fetchOfMain) {
		t.Errorf("a proof of a baseline cut from a side branch exited %d; want %d, naming %s and %s", code, exitNoAnswer, side, fetchOfMain)
	}
	head, err := craftedHead(t, withSide)()
	if err != nil {
		t.Fatal(err)
	}
	ofThePins := &proof{repo: repo.dir, head: head, drivers: t.TempDir()}
	if _, err := ofThePins.baselines(context.Background()); err == nil || !strings.Contains(err.Error(), side) || !strings.Contains(err.Error(), pinsPath) || strings.Contains(err.Error(), fetchOfMain) {
		t.Errorf("a proof over the history of the pins, which lacks %s, ends with %v; want the file %s, and no fetch of main", side, err, pinsPath)
	}
}

func checkoutRoot(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = testcheckout.Dir(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("find the checkout's root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

var embeddedSources = &sourceBuilds{}

var (
	embeddedHistoryRepo    string
	embeddedHistoryDrivers string
)

func embeddedProof(t *testing.T) (*proof, []pgmigrate.Migration) {
	t.Helper()
	server := testServer(t)
	head, err := embeddedHead()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	repo := embeddedHistoryRepo
	if repo == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the Bazel proof requires its BASELINE_HISTORY runfile")
		}
		repo = checkoutRoot(t)
	}
	p := &proof{log: &testLog{t: t}, server: server, repo: repo, head: head, lists: shipped, scratch: t.TempDir(), sources: embeddedSources, drivers: embeddedHistoryDrivers}
	baselines, err := p.baselines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if embeddedHistoryDrivers != "" {
		release := baselines[len(baselines)-1].Baseline.Release
		if err := requireDriverOf(filepath.Join(embeddedHistoryDrivers, "release-driver-"+release), release); err != nil {
			t.Fatal(err)
		}
		for _, baseline := range baselines {
			source := baseline.Baseline.From
			if err := requireDriverOf(filepath.Join(embeddedHistoryDrivers, "source-driver-"+source), source); err != nil {
				t.Fatal(err)
			}
		}
	}
	return p, baselines
}

func TestTheBaselineEqualsItsHistory(t *testing.T) {
	t.Parallel()
	p, baselines := embeddedProof(t)
	for _, baseline := range baselines {
		t.Run(baseline.Name, func(t *testing.T) {
			t.Parallel()
			own := *p
			own.log = &testLog{t: t}
			findings, err := own.history(context.Background(), baseline)
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) > 0 {
				t.Errorf("the findings:%s", findingsOf(findings))
			}
		})
	}
}

func TestTheBaselineUpgradesADatabaseThePreBaselineSetMigrated(t *testing.T) {
	t.Parallel()
	p, baselines := embeddedProof(t)
	findings, err := p.upgrade(context.Background(), baselines[len(baselines)-1])
	if err != nil {
		t.Fatalf("the upgrade: %v", err)
	}
	if len(findings) > 0 {
		t.Errorf("the upgrade:%s", findingsOf(findings))
	}
}
