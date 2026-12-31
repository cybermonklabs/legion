package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheRestoreCommandTakesTheDumpThatItsFlagNames restores a dump of 25 hours, one part of which was
// changed, by the command's own arguments. The command refuses the dump's age, and with the dump's
// snapshot named it goes on to the part.
func TestTheRestoreCommandTakesTheDumpThatItsFlagNames(t *testing.T) {
	t.Parallel()
	snapshot := time.Now().Add(-25 * time.Hour).UTC().Truncate(time.Second)
	dump := writeRestoreTestDump(t, snapshot)
	const part = "masked-post-data.sql"
	if err := os.WriteFile(filepath.Join(dump.dir, part), []byte("-- changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dsnFile := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsnFile, []byte(restoreTestTarget(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "-accept-dump " + snapshot.Format(time.RFC3339)},
		{[]string{"-accept-dump", snapshot.Format(time.RFC3339), "-accept-dump-reason", "a test"}, "part " + part},
	} {
		err := runRestore(append([]string{"-dump", dump.dir, "-dump-prefix", "dumps/test/", "-dsn-file", dsnFile}, c.args...))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("loadgen restore %q answered %v, want a refusal with %q", c.args, err, c.want)
		}
	}
}

// TestTheRestoreRecordsTheAcceptedProjectsThatTheDumpHolds restores a dump that holds the project RST
// by the command's own arguments. A bad list or reason is refused before a table is made. A key that
// the dump lacks is refused once the dump is loaded, and the source's record then stands with no
// project accepted. With RST listed the record says how many are listed and why, and names none.
func TestTheRestoreRecordsTheAcceptedProjectsThatTheDumpHolds(t *testing.T) {
	t.Parallel()
	const reason = "a test keeps it"
	dump := writeRestoreTestDump(t, restoreRecentSnapshot())
	restore := func(target, list, reason string) error {
		return runRestore([]string{"-dump", dump.dir, "-dump-prefix", "dumps/test/", "-dsn-file", credentialFileAt(t, "dsn", target),
			"-accept-private-projects", credentialFileAt(t, "accepted", list), "-accept-private-reason", reason})
	}
	source := func(target string) copySource {
		t.Helper()
		restored, err := store.Open(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		defer restored.Pool.Close()
		src, held, err := readRestoreSource(t.Context(), restored.Pool)
		if err != nil || !held {
			t.Fatalf("read the restore's source record: held %t, %v", held, err)
		}
		return src
	}
	refused := func(err error, says string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), says) || strings.Contains(err.Error(), "RST") || strings.Contains(err.Error(), "SEED") {
			t.Errorf("the restore ended with %v, want a refusal that says %q and names no project", err, says)
		}
	}

	target := restoreTestTarget(t)
	refused(restore(target, "RST\nrst\n", reason), "line 2 is no project key")
	refused(restore(target, "RST\n", "for RST"), "holds a key")
	refused(restore(target, "RST\n", ""), "are given together")
	if n := restoreTestPublicTables(t, target); n != 0 {
		t.Fatalf("the restores with a bad list or reason left %d tables, want none", n)
	}
	refused(restore(target, "RST\nSEED1\n", reason), "does not hold: 1")
	if src := source(target); src.Kind != copySourceDump || src.AcceptedPrivateProjects != nil {
		t.Errorf("after a key that the dump lacks the source's record is %+v, want the dump with no project accepted", src)
	}

	target = restoreTestTarget(t)
	if err := restore(target, "RST\n", reason); err != nil {
		t.Fatalf("the restore with the dump's own project listed ended with %v", err)
	}
	if got := source(target).AcceptedPrivateProjects; got == nil || got.Listed != 1 || got.NotPublic != nil || got.Reason != reason {
		t.Errorf("the source's record holds %+v of the listed projects, want 1 listed, the reason, and no count of those not public", got)
	}
}

func TestASeedsRestoreTakesNoAcceptedProjects(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	err := runRestore([]string{"-seed-manifest", filepath.Join(dir, "seed.json"), "-seed-issue", "SEED1-1", "-seed-dir", dir, "-dsn-file", filepath.Join(dir, "dsn"),
		"-accept-private-projects", credentialFileAt(t, "accepted", "SEED1\n"), "-accept-private-reason", "a test"})
	if err == nil || !strings.Contains(err.Error(), "-accept-private-projects goes with -dump or -dump-bucket: a seed's projects are made up") {
		t.Errorf("a seed's restore with -accept-private-projects ended with %v, want it refused", err)
	}
}
