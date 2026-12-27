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
			return opened.MigrateSet(ctx, files)
		}}, nil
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
		code := runProve(args, &stdout, &stderr, craftedHead(t, set))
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
	if code, out := prove(t, set.with(crafted{"0002_baseline.up.sql": baseline})); code != exitNoAnswer || !strings.Contains(out, side) || !strings.Contains(out, "git fetch origin main") {
		t.Errorf("a proof of a baseline cut from a side branch exited %d; want %d, naming %s and git fetch origin main", code, exitNoAnswer, side)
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

// embeddedSources is the source builds the two proofs of the embedded set share, so the source
// commit's driver is built once for both. TestMain makes its directory and removes it.
var embeddedSources = &sourceBuilds{}

// embeddedHistoryRepo is the proof part's declared Git fixture, and embeddedHistoryDrivers holds the
// drivers that Bazel built from its commits. Native tests use the checkout and build their own.
var embeddedHistoryRepo, embeddedHistoryDrivers string

func embeddedProof(t *testing.T) (*proof, []pgmigrate.Migration) {
	t.Helper()
	server := testServer(t)
	head, err := embeddedHead()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	repo := embeddedHistoryRepo
	toolchain := "local"
	if repo == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the Bazel proof requires its BASELINE_HISTORY runfile")
		}
		repo = checkoutRoot(t)
		toolchain = "auto"
	}
	p := &proof{log: &testLog{t: t}, server: server, repo: repo, head: head, scratch: t.TempDir(), sources: embeddedSources, toolchain: toolchain}
	baselines, err := p.baselines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if embeddedHistoryDrivers != "" {
		release := baselines[len(baselines)-1].Baseline.Release
		p.releaseDriver = filepath.Join(embeddedHistoryDrivers, releaseDriverPrefix+release)
		if err := requireDriverOf(p.releaseDriver, release); err != nil {
			t.Fatal(err)
		}
		for _, baseline := range baselines {
			if _, ok := embeddedSources.built[baseline.Baseline.From]; !ok {
				t.Fatalf("the fixture baseline_history holds no driver of %s, the source commit of %s", baseline.Baseline.From, baseline.Name)
			}
		}
	}
	return p, baselines
}

func TestTheBaselineEqualsItsHistory(t *testing.T) {
	t.Parallel()
	p, baselines := embeddedProof(t)
	for _, baseline := range baselines {
		findings, err := p.history(context.Background(), baseline)
		if err != nil {
			t.Fatalf("the history of %s: %v", baseline.Name, err)
		}
		if len(findings) > 0 {
			t.Errorf("the history of %s:%s", baseline.Name, findingsOf(findings))
		}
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
