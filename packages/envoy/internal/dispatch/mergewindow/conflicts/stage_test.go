package conflicts_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/testexec"
)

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
	// Record argv and make receive-pack fail with the header in stderr. Other commands use git.
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %q\nfor arg do\n if [ \"$arg\" = push ]; then\n  printf 'push-fault: %%s\\n' \"$GIT_CONFIG_VALUE_0\" >&2\n  exit 1\n fi\ndone\nexec %q \"$@\"\n", argv, realGit)
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	req.Push, req.Ref, req.ExpectSHA = true, "automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1", built.SHA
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
	req.Ref = "automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1"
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

// A request of no members pushes its base itself to the staging ref, as the tree check pushes a
// merge group's head; without push it is refused, since there is no chain to build.
func TestStagePushesABaseAloneToTheStagingRef(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	head := o.Commit(t, work, o.SHA("main"), "merge group head", map[string]string{"group.txt": "group\n"})
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	const ref = "automation/merge-bot/019b0420-1234-7123-8123-123456789abc/1"
	answer, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: head, Push: true, Ref: ref, ExpectSHA: head})
	if err != nil || !answer.Pushed || answer.SHA != head || answer.Changed {
		t.Fatalf("push of the base alone = %+v, %v", answer, err)
	}
	if refs := o.Git(t, work, "ls-remote", "--heads", "origin", ref); !strings.HasPrefix(refs, head+"\t") {
		t.Fatalf("the ref holds %q, want %s", refs, head)
	}
	if _, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: head}); err == nil || !strings.Contains(err.Error(), "or none with push") {
		t.Fatalf("a request of no members without push = %v, want refused", err)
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
