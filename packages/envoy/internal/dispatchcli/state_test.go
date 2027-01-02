package dispatchcli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
)

func TestStateRights(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	state := localState{getenv: func(string) string { return dir }}
	if got, known := state.HeldRights(); known || got != nil {
		t.Fatalf("Missing rights file returned %v, %t", got, known)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Reading rights created %s: %v", dir, err)
	}
	if err := state.SaveRights([]clikit.Right{"person"}); err != nil {
		t.Fatal(err)
	}
	if got, known := state.HeldRights(); !known || !reflect.DeepEqual(got, []clikit.Right{"person"}) {
		t.Fatalf("Saved rights returned %v, %t", got, known)
	}
	if err := state.SaveRights(nil); err != nil {
		t.Fatal(err)
	}
	if got, known := state.HeldRights(); !known || len(got) != 0 {
		t.Fatalf("Empty rights returned %v, %t", got, known)
	}
	st, err := os.Stat(filepath.Join(dir, "held-rights.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Errorf("Rights mode = %o", st.Mode().Perm())
	}
}

func TestConcurrentSessionState(t *testing.T) {
	for _, useLock := range []bool{true, false} {
		t.Run(fmt.Sprintf("lock=%t", useLock), func(t *testing.T) {
			root := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			start := func(name string) *exec.Cmd {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStateWriterProcess$")
				cmd.Env = []string{"DISPATCH_STATE_TEST_ROOT=" + root, "DISPATCH_STATE_TEST_WRITER=" + name, fmt.Sprintf("DISPATCH_STATE_TEST_LOCK=%t", useLock)}
				cmd.Stderr = os.Stderr
				cmd.Stdout = os.Stdout
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				return cmd
			}
			first, second := start("first"), start("second")
			firstErr, secondErr := first.Wait(), second.Wait()
			if firstErr != nil || secondErr != nil {
				t.Fatalf("State writers: %v, %v", firstErr, secondErr)
			}
			dir := filepath.Join(root, "sessions", "example-session")
			data, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			var state SessionMemory
			if err := json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			sort.Strings(state.Follows)
			if useLock && !reflect.DeepEqual(state.Follows, []string{"first", "second"}) {
				t.Errorf("Lost a concurrent write: %v", state.Follows)
			}
			if !useLock && len(state.Follows) != 1 {
				t.Errorf("Unlocked control kept %v, want one write to be lost", state.Follows)
			}
			ledger, err := os.ReadFile(filepath.Join(dir, "results.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(ledger)), "\n")
			if len(lines) != 2 {
				t.Fatalf("Ledger recorded %d lines, want 2", len(lines))
			}
			for _, line := range lines {
				var record ResultEntry
				if err := json.Unmarshal([]byte(line), &record); err != nil || record.At != "2024-01-01T00:00:00.000Z" || record.Tool != "dispatch_follow" {
					t.Errorf("Ledger entry %q: %#v, %v", line, record, err)
				}
			}
		})
	}
}

func TestStateWriterProcess(t *testing.T) {
	root := os.Getenv("DISPATCH_STATE_TEST_ROOT")
	if root == "" {
		return
	}
	writer := os.Getenv("DISPATCH_STATE_TEST_WRITER")
	state := localState{
		getenv: func(string) string { return root },
		clock:  fixedStateClock{time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
	update := func(memory *SessionMemory) error {
		memory.Follows = append(memory.Follows, writer)
		return nil
	}
	entry := ResultEntry{Tool: "dispatch_follow"}
	if os.Getenv("DISPATCH_STATE_TEST_LOCK") == "true" {
		if err := state.UpdateSession("example-session", update, &entry); err != nil {
			t.Fatal(err)
		}
		return
	}
	other := "second"
	if writer == other {
		other = "first"
	}
	if err := state.updateSession("example-session", func(memory *SessionMemory) error {
		if err := os.WriteFile(filepath.Join(root, writer), nil, 0600); err != nil {
			return err
		}
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		observe := time.NewTicker(time.Millisecond)
		defer observe.Stop()
		for {
			_, err := os.Stat(filepath.Join(root, other))
			if err == nil {
				return update(memory)
			}
			if !os.IsNotExist(err) {
				return err
			}
			select {
			case <-observe.C:
			case <-deadline.C:
				return fmt.Errorf("second unlocked writer did not read the state")
			}
		}
	}, &entry); err != nil {
		t.Fatal(err)
	}
}

type fixedStateClock struct{ now time.Time }

func (c fixedStateClock) Now() time.Time                     { return c.now }
func (fixedStateClock) After(time.Duration) <-chan time.Time { panic("unexpected timer") }
