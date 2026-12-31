package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
