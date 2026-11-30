package legion

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stateReaderDaemon serves the observed golden to a request presenting token as its bearer, and the
// daemon's 403 to every other, as a daemon's stateReader does (dispatch://INFRA-6740). It counts
// the requests it was sent.
func stateReaderDaemon(t *testing.T, token string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	body, err := os.ReadFile(daemonAPIFixture("observed-state.json"))
	if err != nil {
		t.Fatalf("read the observed golden: %v", err)
	}
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"Invalid state read credential"}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server, calls
}

// goldenProject is the project the observed golden's daemon serves.
func goldenProject(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(daemonAPIFixture("observed-state.json"))
	if err != nil {
		t.Fatalf("read the observed golden: %v", err)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil || state.Daemon == nil || state.Daemon.Project == "" {
		t.Fatalf("the observed golden names no project (%v)", err)
	}
	return state.Daemon.Project
}

// A whole read presents the read-only bearer Dispatch holds for the setting's project, the file of
// that project's key in DISPATCH_LEGION_STATE_TOKEN_DIR, read at the read, so a rotation needs no
// restart. A directory naming no file for the project, or no directory at all, presents nothing,
// which a daemon that requires a credential refuses: the read fails naming the 403. Another
// project's file is never presented.
func TestAWholeReadPresentsTheProjectsStateToken(t *testing.T) {
	t.Parallel()
	const token = "state-reader-bearer-for-dispatch-tests"
	project := goldenProject(t)
	server, _ := stateReaderDaemon(t, token)
	setting := Settings{Project: project, StateURL: server.URL}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if read := fetchWhole(t.Context(), setting, dir, time.Now(), time.Now); read.failure != nil || !read.observed {
		t.Fatalf("a whole read with the project's token = failure %v, observed %v; want a good read", read.failure, read.observed)
	}

	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "OTHER"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tokenDir := range map[string]string{"no directory": "", "no file for the project": other} {
		read := fetchWhole(t.Context(), setting, tokenDir, time.Now(), time.Now)
		if !errors.Is(read.failure, ErrUnavailable) || !strings.Contains(read.failure.Error(), "answered 403") {
			t.Errorf("%s: a whole read = failure %v, want the daemon's 403", name, read.failure)
		}
	}
}

// A token file the read cannot use fails the read before the daemon is called, naming the setting
// and the project and never the file's contents.
func TestAWholeReadRefusesAStateTokenItCannotRead(t *testing.T) {
	t.Parallel()
	project := goldenProject(t)
	server, calls := stateReaderDaemon(t, "unused")
	setting := Settings{Project: project, StateURL: server.URL}

	unreadable := t.TempDir()
	if err := os.Mkdir(filepath.Join(unreadable, project), 0o700); err != nil {
		t.Fatal(err)
	}
	blank := t.TempDir()
	if err := os.WriteFile(filepath.Join(blank, project), []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"a directory in the file's place": unreadable, "a blank file": blank} {
		read := fetchWhole(t.Context(), setting, dir, time.Now(), time.Now)
		if read.failure == nil || !strings.Contains(read.failure.Error(), "DISPATCH_LEGION_STATE_TOKEN_DIR") || !strings.Contains(read.failure.Error(), project) {
			t.Errorf("%s: a whole read = failure %v, want one naming DISPATCH_LEGION_STATE_TOKEN_DIR and %s", name, read.failure, project)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the daemon was called %d times, want none for a token the read cannot use", n)
	}
}
