package conflicts_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io/fs"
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
