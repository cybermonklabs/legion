package conflicts_test

import (
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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

func TestAStagingDeleteReadsNoRepositoryAboveTheWorkersGitDirectory(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	ref := conflicts.StagingRef(conflicts.GitHubStagingRefs, "019b0420-1234-7123-8123-123456789abc", 1)
	o.Git(t, work, "push", "--quiet", "origin", o.SHA("m_new")+":refs/heads/"+ref)
	checkout := t.TempDir()
	gitOutput(t, checkout, "init", "--quiet", checkout)
	gitOutput(t, checkout, "config", "url.file:///nowhere/.insteadOf", "file://")
	server := httptest.NewServer(conflicts.NewHandler(filepath.Join(checkout, "worker"), o.URL(), 1))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	if err := client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{ref}}); err != nil {
		t.Fatalf("delete %s by a worker whose git directory is inside a checkout: %v", ref, err)
	}
	if refs := o.Git(t, work, "ls-remote", "origin", "refs/heads/automation/*"); refs != "" {
		t.Fatalf("refs left after their delete: %s", refs)
	}
}
