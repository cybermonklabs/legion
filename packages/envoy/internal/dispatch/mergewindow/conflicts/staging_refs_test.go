package conflicts_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

// The worker pushes and deletes the staging refs of each tester and of the shadow: <staging>/<n>
// from n = 1, under automation/merge-bot/ for the GitHub tester, automation/merge-bot-build/ for the
// build-service tester and automation/merge-bot-shadow/ for the shadow. It refuses any other ref,
// the bare <prefix><staging> among them.
func TestTheWorkerPushesAndDeletesTheStagingRefsOfEachTester(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	req := conflicts.StageRequest{Repo: "o/r", Base: o.SHA("main"), Members: []conflicts.StageMember{{Number: 1, Head: o.SHA("m_new")}}}
	built, err := client.Stage(t.Context(), req)
	if err != nil || built.SHA == "" || built.Conflict != nil {
		t.Fatalf("staging build = %+v, %v", built, err)
	}
	const staging = "019b0420-1234-7123-8123-123456789abc"
	push := func(ref string) (conflicts.StageAnswer, error) {
		p := req
		p.Push, p.Ref, p.ExpectSHA = true, ref, built.SHA
		return client.Stage(t.Context(), p)
	}
	var pushed []string
	for _, tc := range []struct{ prefix, want string }{
		{conflicts.GitHubStagingRefs, "automation/merge-bot/"},
		{conflicts.BuildStagingRefs, "automation/merge-bot-build/"},
		{conflicts.ShadowStagingRefs, "automation/merge-bot-shadow/"},
	} {
		for n := 1; n <= 2; n++ {
			ref := conflicts.StagingRef(tc.prefix, staging, n)
			if want := tc.want + staging + "/" + strconv.Itoa(n); ref != want {
				t.Fatalf("StagingRef(%q, %s, %d) = %q, want %q", tc.prefix, staging, n, ref, want)
			}
			if answer, err := push(ref); err != nil || !answer.Pushed || answer.SHA != built.SHA {
				t.Fatalf("push %s = %+v, %v; want %s pushed", ref, answer, err, built.SHA)
			}
			if got, want := o.Git(t, work, "ls-remote", "origin", "refs/heads/"+ref), built.SHA+"\trefs/heads/"+ref; got != want {
				t.Fatalf("origin's %s = %q, want %q", ref, got, want)
			}
			pushed = append(pushed, ref)
		}
	}
	if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: pushed}); err != nil {
		t.Fatalf("delete %v: %v", pushed, err)
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"); refs != "" {
		t.Fatalf("refs left after their delete: %s", refs)
	}
	for _, ref := range []string{
		"automation/merge-bot/" + staging,
		"automation/merge-bot-build/" + staging,
		"automation/merge-bot-shadow/" + staging,
		"automation/merge-bot-build/" + staging + "/0",
		"automation/merge-bot/build/" + staging + "/1",
		"automation/merge-bot-other/" + staging + "/1",
		"automation/merge-bot-build/" + strings.ToUpper(staging) + "/1",
	} {
		if answer, err := push(ref); err == nil || !strings.Contains(err.Error(), "ref must be") {
			t.Fatalf("push %s = %+v, %v; want the worker's refusal of the ref", ref, answer, err)
		}
		if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{ref}}); err == nil || !strings.Contains(err.Error(), "ref must be") {
			t.Fatalf("delete %s = %v; want the worker's refusal of the ref", ref, err)
		}
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"); refs != "" {
		t.Fatalf("a refused ref reached origin: %s", refs)
	}
}

func TestAWorkersFirstStagingDeleteTakesTheOriginsFormat(t *testing.T) {
	t.Parallel()
	const staging = "019b0420-1234-7123-8123-123456789abc"
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			o := mergewindowtest.NewOriginFormat(t, format)
			work := o.Clone(t)
			absent := conflicts.StagingRef(conflicts.GitHubStagingRefs, staging, 1)
			deleted := conflicts.StagingRef(conflicts.GitHubStagingRefs, staging, 2)
			alsoDeleted := conflicts.StagingRef(conflicts.BuildStagingRefs, staging, 2)
			unnamed := conflicts.StagingRef(conflicts.GitHubStagingRefs, staging, 3)
			for _, ref := range []string{deleted, alsoDeleted, unnamed} {
				o.Git(t, work, "push", "--quiet", "origin", o.SHA("m_new")+":refs/heads/"+ref)
			}
			gitDir := t.TempDir()
			h := conflicts.NewHandler(gitDir, o.URL(), 1)
			server := httptest.NewServer(h)
			defer server.Close()
			client := conflicts.NewClient(server.URL, server.Client())
			if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{absent, deleted, alsoDeleted}}); err != nil {
				t.Fatalf("the worker's first request, a delete: %v", err)
			}
			if got, want := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"), o.SHA("m_new")+"\trefs/heads/"+unnamed; got != want {
				t.Fatalf("staging refs after the delete = %q, want the unnamed one alone, %q", got, want)
			}
			if got := o.Git(t, filepath.Join(gitDir, "o", "r"), "rev-parse", "--show-object-format"); got != format {
				t.Errorf("the worker's clone names objects in %s, want %s", got, format)
			}
			stats, _ := conflicts.Stats(h, "o/r")
			for _, subcommand := range []string{"ls-remote", "init", "push"} {
				if calls := stats.Git[subcommand].Calls; calls != 1 {
					t.Errorf("the delete ran git %s %d times, want once", subcommand, calls)
				}
			}
			answer, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{
				{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}}})
			if err != nil || len(answer.Answers) != 1 || answer.Answers[0].Verdict != conflicts.VerdictConflict {
				t.Fatalf("the question after the delete: %+v, %v; want a conflict", answer, err)
			}
		})
	}
}

func TestAStagingDeleteReplacesAnEmptyCloneOfAnotherFormat(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOriginFormat(t, "sha256")
	work := o.Clone(t)
	o.Git(t, work, "push", "--quiet", "origin", o.SHA("m_new")+":refs/heads/"+stagingRef)
	gitDir := t.TempDir()
	clone := filepath.Join(gitDir, "o", "r")
	if err := os.MkdirAll(filepath.Dir(clone), 0o700); err != nil {
		t.Fatal(err)
	}
	o.Git(t, filepath.Dir(clone), "init", "--bare", "--quiet", "--template=", "--object-format=sha1", "--", clone)
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 1))
	defer server.Close()
	if err := conflicts.NewClient(server.URL, server.Client()).DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{stagingRef}}); err != nil {
		t.Fatalf("delete %s with an empty SHA-1 clone kept: %v", stagingRef, err)
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"); refs != "" {
		t.Fatalf("refs left after their delete: %s", refs)
	}
	if got := o.Git(t, clone, "rev-parse", "--show-object-format"); got != "sha256" {
		t.Errorf("the worker's clone names objects in %s, want sha256", got)
	}
}

func TestAStagingDeleteReadsNoRepositoryAboveTheWorkersGitDirectory(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	o.Git(t, work, "push", "--quiet", "origin", o.SHA("m_new")+":refs/heads/"+stagingRef)
	checkout := t.TempDir()
	o.Git(t, checkout, "init", "--quiet", "--template=")
	o.Git(t, checkout, "config", "url.file:///nowhere/.insteadOf", "file://")
	server := httptest.NewServer(conflicts.NewHandler(filepath.Join(checkout, "worker"), o.URL(), 1))
	defer server.Close()
	if err := conflicts.NewClient(server.URL, server.Client()).DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{stagingRef}}); err != nil {
		t.Fatalf("delete %s by a worker whose git directory is inside a checkout: %v", stagingRef, err)
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"); refs != "" {
		t.Fatalf("refs left after their delete: %s", refs)
	}
}

func TestDiskPressureRefusesAStagingDeleteBeforeGit(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	o.Git(t, work, "push", "--quiet", "origin", o.SHA("m_new")+":refs/heads/"+stagingRef)
	gitDir := t.TempDir()
	h := conflicts.NewDiskGuardedHandler(gitDir, o.URL(), 1)
	conflicts.SetGitVolumeStat(h, func(_ string, volume *syscall.Statfs_t) error {
		volume.Blocks, volume.Bavail, volume.Bsize = 100, 20, 4096
		return nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	status, text := postDelete(t, server, conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{stagingRef}})
	if status != http.StatusServiceUnavailable || !strings.Contains(text, "git disk pressure") {
		t.Fatalf("a delete under disk pressure: %d %s, want 503 naming git disk pressure", status, text)
	}
	if stats, _ := conflicts.Stats(h, "o/r"); len(stats.Git) != 0 {
		t.Fatalf("the refused delete ran git commands: %+v", stats.Git)
	}
	if entries, err := os.ReadDir(gitDir); err != nil || len(entries) != 0 {
		t.Fatalf("the refused delete wrote git state: %v (%v)", entries, err)
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/"+stagingRef); refs == "" {
		t.Fatal("the refused delete deleted its ref")
	}
}

func TestAStagingDeleteKeepsTheTokenOfItsFirstReadOutOfArgvAndErrors(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	const token = "staging-token-7f5c2431"
	header := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> %s\nfor arg do\n if [ \"$arg\" = ls-remote ]; then\n  printf 'read-fault: %%s\\n' \"$GIT_CONFIG_VALUE_0\" >&2\n  exit 1\n fi\ndone\nexec %s \"$@\"\n", shellword.Word(argv), shellword.Word(realGit))
	if err := testexec.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "file:///unreadable", 1))
	defer server.Close()
	status, text := postDelete(t, server, conflicts.DeleteRefsRequest{Repo: "o/r", Token: token, Refs: []string{stagingRef}})
	if status != http.StatusInternalServerError || !strings.Contains(text, "read-fault: Authorization: Basic [redacted]") {
		t.Fatalf("a delete whose read fails: %d %s, want 500 with the read's credential redacted", status, text)
	}
	args, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(args, []byte("\nls-remote\n")) {
		t.Fatalf("the recorder saw no read: %s", args)
	}
	if bytes.Contains(args, []byte(token)) || bytes.Contains(args, []byte(header)) {
		t.Fatal("the read's argv contains the credential")
	}
}

func postDelete(t *testing.T, server *httptest.Server, req conflicts.DeleteRefsRequest) (int, string) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Post(server.URL+"/v1/staging-refs/delete", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(text)
}
