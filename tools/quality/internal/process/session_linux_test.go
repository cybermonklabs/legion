//go:build linux

package process

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeStat(t *testing.T, root string, pid int, comm, state string, group, session int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0], fields[2], fields[3], fields[19] = state, strconv.Itoa(group), strconv.Itoa(session), "123"
	line := strconv.Itoa(pid) + " (" + comm + ") " + strings.Join(fields, " ") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveSessionIncludesOtherGroupsAndIgnoresExitedProcesses(t *testing.T) {
	root := t.TempDir()
	writeStat(t, root, 10, "leader", "S", 10, 10)
	writeStat(t, root, 11, "bash) a (b", "R", 11, 10)
	writeStat(t, root, 12, "sibling", "S", 12, 12)
	writeStat(t, root, 13, "zombie", "Z", 10, 10)
	writeStat(t, root, 14, "dead", "X", 10, 10)
	writeStat(t, root, 15, "dead", "x", 10, 10)
	if err := os.Mkdir(filepath.Join(root, "16"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := liveSession(root, 10, time.Now().Add(time.Minute))
	want := []member{{pid: 10, start: "123"}, {pid: 11, start: "123"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("liveSession = %+v, %v; want %+v (not zombies, other sessions or vanished processes)", got, err, want)
	}
	fields, comm, err := StatAfterComm(root, 11)
	if err != nil || comm != "bash) a (b" || fields[3] != "10" {
		t.Fatalf("StatAfterComm = %v, %q, %v; want the full comm and session 10", fields, comm, err)
	}
}

func TestLiveSessionDoesNotTreatUnreadableMembershipAsEmpty(t *testing.T) {
	for _, stat := range []string{"11 no comm\n", "11 (short) S 1\n", "11 (bad session) S 1 11 invalid 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 123\n"} {
		t.Run(strings.TrimSpace(stat), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "11")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := liveSession(root, 10, time.Now().Add(time.Minute)); err == nil {
				t.Fatal("unreadable session membership was reported as an empty session")
			}
		})
	}
	if _, err := liveSession(filepath.Join(t.TempDir(), "missing"), 10, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("missing /proc was reported as an empty session")
	}
}

func TestLiveSessionHonorsCleanupBound(t *testing.T) {
	root := t.TempDir()
	writeStat(t, root, 10, "leader", "S", 10, 10)
	if _, err := liveSession(root, 10, time.Now().Add(-time.Second)); err == nil || !strings.Contains(err.Error(), "cleanup bound") {
		t.Fatalf("expired session scan returned %v, want a cleanup-bound error", err)
	}
}
