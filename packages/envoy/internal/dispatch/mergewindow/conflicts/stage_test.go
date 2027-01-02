package conflicts_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

const stagingRef = "automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1"

//nolint:paralleltest // The maintenance recovery check sets the package's store budget.
func TestDiskPressureRefusesStagingBurstAndAllowsRecovery(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	handler := conflicts.NewDiskGuardedHandler(gitDir, o.URL(), 2)
	var total, available atomic.Uint64
	total.Store(100)
	var knownBlockSize atomic.Bool
	knownBlockSize.Store(true)
	conflicts.SetGitVolumeStat(handler, func(path string, volume *syscall.Statfs_t) error {
		if path != gitDir {
			return fmt.Errorf("measured %q, not the worker volume %q", path, gitDir)
		}
		volume.Blocks, volume.Bavail = total.Load(), available.Load()
		if knownBlockSize.Load() {
			volume.Bsize = 4096
		}
		return nil
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	req := conflicts.StageRequest{
		Repo: "o/r", Base: o.SHA("main"),
		Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	refused := func() error {
		resp, err := server.Client().Post(server.URL+"/v1/staging", "application/json", bytes.NewReader(body))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		text, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusServiceUnavailable || !bytes.Contains(text, []byte("git disk pressure")) {
			return fmt.Errorf("staging under disk pressure: %s: %s", resp.Status, text)
		}
		return nil
	}
	available.Store(20)
	var burst sync.WaitGroup
	for range 16 {
		burst.Go(func() {
			if err := refused(); err != nil {
				t.Error(err)
			}
		})
	}
	burst.Wait()
	if entries, err := os.ReadDir(gitDir); err != nil || len(entries) != 0 {
		t.Fatalf("refused requests wrote Git state: %v (%v)", entries, err)
	}

	client := conflicts.NewClient(server.URL, server.Client())
	total.Store(1 << 28)
	available.Store(1 << 20)
	if err := refused(); err != nil {
		t.Fatalf("exactly 4 GiB available on a shared disk: %v", err)
	}
	available.Add(1)
	knownBlockSize.Store(false)
	if err := refused(); err != nil {
		t.Fatalf("unreadable block size: %v", err)
	}
	knownBlockSize.Store(true)
	if shared, err := client.Stage(t.Context(), req); err != nil || shared.SHA == "" {
		t.Fatalf("4 GiB and one block available on a shared disk: %+v, %v", shared, err)
	}
	total.Store(100)
	available.Store(21)
	first, err := client.Stage(t.Context(), req)
	if err != nil || first.SHA == "" {
		t.Fatalf("staging with room: %+v, %v", first, err)
	}
	conflicts.SetStoreBudget(t, 4096)
	planted := filepath.Join(gitDir, "o", "r", "comparison-objects", "unused-fixture")
	if err := os.WriteFile(planted, bytes.Repeat([]byte{'x'}, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	available.Store(20)
	if err := refused(); err != nil {
		t.Fatal(err)
	}
	conflicts.WaitMaintenance(handler)
	if _, err := os.Stat(planted); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pressure blocked collection of comparison objects: %v", err)
	}
	available.Store(21)
	second, err := client.Stage(t.Context(), req)
	if err != nil || second.SHA != first.SHA {
		t.Fatalf("staging after maintenance: %+v, %v; want %s", second, err, first.SHA)
	}
}

func TestStageKeepsTheTokenOutOfArgvAndErrors(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	const token = "staging-token-7f5c2431"
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	req := conflicts.StageRequest{Repo: "o/r", Token: token, Base: o.SHA("main"), Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}}}
	built, err := client.Stage(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %s\nfor arg do\n if [ \"$arg\" = push ]; then\n  printf 'push-fault: %%s\\n' \"$GIT_CONFIG_VALUE_0\" >&2\n  exit 1\n fi\ndone\nexec %s \"$@\"\n", shellword.Word(argv), shellword.Word(realGit))
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	req.Push, req.Ref, req.ExpectSHA = true, stagingRef, built.SHA
	_, err = client.Stage(t.Context(), req)
	if err == nil || !strings.Contains(err.Error(), "push-fault") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("push error did not exercise redaction: %v", err)
	}
	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), header) {
		t.Fatalf("push error leaked credentials: %v", err)
	}
	args, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(args, []byte("\npush\n")) {
		t.Fatalf("recorder saw no push: %s", args)
	}
	if bytes.Contains(args, []byte(token)) || bytes.Contains(args, []byte(header)) {
		t.Fatal("push argv contains the credential")
	}
	read := 0
	if err := filepath.WalkDir(gitDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		if bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(header)) {
			t.Errorf("%s holds the staging token", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("read no worker file")
	}
}

func TestStageRefusesAStaleStackWithItsUpperMember(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.SHA("main")
	lower := o.Commit(t, work, base, "lower layer", map[string]string{"lower.txt": "one\n"})
	upper := o.Commit(t, work, lower, "upper layer", map[string]string{"upper.txt": "upper\n"})
	movedLower := o.Commit(t, work, lower, "lower layer moved", map[string]string{"lower.txt": "two\n"})
	currentUpper := o.Commit(t, work, movedLower, "current upper layer", map[string]string{"upper.txt": "upper\n"})
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	req := conflicts.StageRequest{Repo: "o/r", Base: base, Members: []conflicts.StageMember{{Number: 11, Head: movedLower}, {Number: 12, Head: currentUpper, Below: movedLower}}}
	control, err := conflicts.NewClient(server.URL, server.Client()).Stage(t.Context(), req)
	if err != nil || control.SHA == "" || len(control.Commits) != 2 {
		t.Fatalf("current stack control = %+v, %v", control, err)
	}
	req.Members[1].Head = upper
	req.Ref = stagingRef
	req.ExpectSHA = control.SHA
	for _, push := range []bool{false, true} {
		req.Push = push
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		res, err := server.Client().Post(server.URL+"/v1/staging", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var refusal struct {
			Code   string `json:"code"`
			Number int    `json:"number"`
		}
		err = json.NewDecoder(res.Body).Decode(&refusal)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusConflict || err != nil || refusal.Code != "stale_stack" || refusal.Number != 12 {
			t.Fatalf("push=%t stale stack refusal: status=%d, body=%+v, decode=%v", push, res.StatusCode, refusal, err)
		}
	}
	if refs := o.Git(t, work, "ls-remote", "--heads", "origin", "automation/merge-bot/*"); refs != "" {
		t.Fatalf("stale stack pushed refs: %s", refs)
	}
}

func TestStageClientReturnsATypedStaleStackRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		status     int
		wantTyped  bool
	}{
		{"stale stack", `{"code":"stale_stack","number":12}`, http.StatusConflict, true},
		{"unknown refusal", `{"code":"another_refusal","number":12}`, http.StatusConflict, false},
		{"transient error", `{"code":"stale_stack","number":12}`, http.StatusInternalServerError, false},
		{"missing member", `{"code":"stale_stack"}`, http.StatusConflict, false},
		{"malformed refusal", `{"code":`, http.StatusConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/staging" {
					t.Errorf("wrong staging request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			_, err := conflicts.NewClient(server.URL, server.Client()).Stage(t.Context(), conflicts.StageRequest{})
			if err == nil {
				t.Fatal("a refused staging request succeeded")
			}
			var stale *conflicts.StaleStackError
			if got := errors.As(fmt.Errorf("build staging: %w", err), &stale); got != tc.wantTyped {
				t.Fatalf("typed stale-stack refusal = %t, want %t: %v", got, tc.wantTyped, err)
			}
			if stale != nil && stale.Number != 12 {
				t.Fatalf("stale upper member = %d, want 12", stale.Number)
			}
		})
	}
}

// The client refuses a staging answer whose staging commit, tree or commits are not whole object
// ids, as the worker refuses such a request, and gives none of it to its caller.
func TestStageClientRefusesAnAnswerWhoseIDsAreNotWhole(t *testing.T) {
	t.Parallel()
	whole, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, body string
		refused    bool
	}{
		{"whole ids", fmt.Sprintf(`{"sha":%q,"tree":%q,"commits":[%q]}`, whole, tree, whole), false},
		{"no member merged", `{"commits":[],"conflicts":[{"number":1,"files":["a.go"],"file_count":1}]}`, false},
		{"a staging commit that is not whole", fmt.Sprintf(`{"sha":"bogus","tree":%q,"commits":["bogus"]}`, tree), true},
		{"a tree that is not whole", fmt.Sprintf(`{"sha":%q,"tree":"tree","commits":[%q]}`, whole, whole), true},
		{"a commit that is not whole", fmt.Sprintf(`{"sha":%q,"tree":%q,"commits":["sha",%q]}`, whole, tree, whole), true},
		{"a short commit", fmt.Sprintf(`{"sha":%q,"tree":%q,"commits":[%q]}`, whole[:12], tree, whole[:12]), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			answer, err := conflicts.NewClient(server.URL, server.Client()).Stage(t.Context(), conflicts.StageRequest{})
			if refused := err != nil; refused != tc.refused {
				t.Fatalf("Stage = %+v, %v; want refused %t", answer, err, tc.refused)
			}
			if tc.refused && (answer.SHA != "" || answer.Tree != "" || len(answer.Commits) != 0) {
				t.Fatalf("the refused answer gave %+v; want none of it", answer)
			}
		})
	}
}
