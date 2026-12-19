package main

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testcheckout"
)

// craftedHead is the head a proof holds a crafted set to: its files as Load reads them, migrated
// with MigrateSet.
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

// The proof compares nothing over a set that holds no baseline, and fails saying so; and it
// refuses a baseline whose source commit is a commit of a side branch, not of main, naming the
// commit, before it builds anything.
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
	baseline := "-- pgmigrate:baseline\n-- pgmigrate:from " + side + "\n-- pgmigrate:release " + onMain + "\n" +
		pgmigrate.CoveredRecord(loaded[0]).Line() + "\ncreate table a (id integer primary key);\n"
	if code, out := prove(t, set.with(crafted{"0002_baseline.up.sql": baseline})); code != exitNoAnswer || !strings.Contains(out, side) || !strings.Contains(out, "git fetch origin main") {
		t.Errorf("a proof of a baseline cut from a side branch exited %d; want %d, naming %s and git fetch origin main", code, exitNoAnswer, side)
	}
}

// checkoutRoot is the root of the checkout the test runs in, whose history holds the commits each
// embedded baseline pins.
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

// embeddedProof is the proof of this binary's embedded set over the checkout the test runs in.
func embeddedProof(t *testing.T) (*proof, []pgmigrate.Migration) {
	t.Helper()
	server := testServer(t)
	head, err := embeddedHead()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	p := &proof{log: &testLog{t: t}, server: server, repo: checkoutRoot(t), head: head, scratch: t.TempDir()}
	baselines, err := p.baselines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p, baselines
}

// Each baseline of this binary's set equals its history: a database the runner of the commit it
// was cut from migrated from empty, against one this binary's runner migrated from empty over that
// commit's files and the baseline.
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

// A database the newest baseline's release migrated from empty takes this binary's migration with
// no baseline run, keeps each row it recorded, and ends equal to a database this binary migrated
// from empty.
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
