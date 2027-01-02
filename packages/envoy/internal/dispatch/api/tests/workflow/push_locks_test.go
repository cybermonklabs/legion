//go:build testhooks

package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	pushLockDispatchURL = "PUSH_LOCK_DISPATCH_URL"
	pushLockSession     = "X-Push-Lock-Session"
	pushLockDaemonRoot  = "../../../../../../daemon"
	pushLockBranch      = "refs/heads/legion/work"
)

func runPushLockDispatch() int {
	if len(os.Args) != 4 || os.Args[1] != "api" || os.Args[2] != "--path" {
		fmt.Fprintf(os.Stderr, "dispatch stand-in: want api --path <path>, got %q\n", os.Args[1:])
		return 2
	}
	request, err := http.NewRequest(http.MethodGet, os.Getenv(pushLockDispatchURL)+os.Args[3], nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	request.Header.Set(pushLockSession, os.Getenv("DISPATCH_SESSION_ID"))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "dispatch stand-in: %d %s %v\n", response.StatusCode, body, err)
		return 1
	}
	_, _ = os.Stdout.Write(body)
	return 0
}

type pushLockAnswer struct {
	Locks []struct {
		Repository    string `json:"repository"`
		Ref           string `json:"ref"`
		Issue         string `json:"issue"`
		Task          string `json:"task"`
		Attempt       string `json:"attempt"`
		Check         string `json:"check"`
		SourceAttempt string `json:"source_attempt"`
		CallerHolds   bool   `json:"caller_holds"`
	} `json:"locks"`
}

func pushLocksOf(t *testing.T, r ciFixRound, caller testserver.TourCaller) pushLockAnswer {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/push-locks"}})
	answer := r.Serve(r.Request(t, route, testserver.TourRequest{As: caller,
		Query: map[string][]string{"repository": {apitest.SettlementRepo}, "ref": {pushLockBranch, "refs/heads/checker/notes"}}}, ""))
	return apitest.DecodeBody[pushLockAnswer](t, apitest.WantStatus(t, "read the push locks", answer, http.StatusOK))
}

type pushLockGit struct {
	t                                    *testing.T
	git, wrapper, remote, work, standIns string
	proxy                                string
}

func (g pushLockGit) env(session string) []string {
	return []string{
		"PATH=" + filepath.Dir(g.wrapper) + ":" + g.standIns + ":" + filepath.Dir(g.git) + ":/usr/bin:/bin",
		"HOME=" + g.t.TempDir(), "TMPDIR=" + g.t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + session, pushLockDispatchURL + "=" + g.proxy,
	}
}

func (g pushLockGit) run(program string, env []string, args ...string) (int, string) {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = g.work, env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), out.String()
	case err != nil:
		g.t.Fatalf("run %s %q: %v\n%s", program, args, err, out.String())
	}
	return 0, out.String()
}

func (g pushLockGit) must(args ...string) string {
	g.t.Helper()
	code, out := g.run(g.git, g.env(""), args...)
	if code != 0 {
		g.t.Fatalf("git %q = %d: %s", args, code, out)
	}
	return strings.TrimSpace(out)
}

func (g pushLockGit) remoteAt(ref string) string {
	g.t.Helper()
	_, out := g.run(g.git, g.env(""), "--git-dir", g.remote, "rev-parse", "--verify", "--quiet", ref)
	return strings.TrimSpace(out)
}

func (g pushLockGit) commit(message string) string {
	g.t.Helper()
	g.must("commit", "--quiet", "--allow-empty", "-m", message)
	return g.must("rev-parse", "HEAD")
}

func newPushLockGit(t *testing.T, r ciFixRound, callers map[string]testserver.TourCaller, beforeAnswer func(session string)) pushLockGit {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is not on PATH: %v", err)
	}
	legion := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: pushLockDaemonRoot + "/cmd/legion"})
	wrapperText, err := os.ReadFile(pushLockDaemonRoot + "/docker/git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "git")
	script := string(wrapperText)
	for _, pair := range [][2]string{{"real=/usr/bin/git", "real='" + git + "'"}, {"legion=/opt/legion/bin/legion", "legion='" + legion + "'"}} {
		if !strings.Contains(script, pair[0]) {
			t.Fatalf("docker/git holds no %q", pair[0])
		}
		script = strings.Replace(script, pair[0], pair[1], 1)
	}
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	standIns := t.TempDir()
	if err := os.Symlink(self, filepath.Join(standIns, "dispatch")); err != nil {
		t.Fatal(err)
	}
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/push-locks"}})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		caller, known := callers[request.Header.Get(pushLockSession)]
		if !known || request.URL.Path != "/api/v2/push-locks" {
			http.Error(w, "the proxy signs no read of "+request.URL.Path+" for this session", http.StatusBadRequest)
			return
		}
		answer := r.Serve(r.Request(t, route, testserver.TourRequest{As: caller, Query: request.URL.Query()}, ""))
		if beforeAnswer != nil {
			beforeAnswer(request.Header.Get(pushLockSession))
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(proxy.Close)
	g := pushLockGit{t: t, git: git, wrapper: wrapper, standIns: standIns, proxy: proxy.URL,
		remote: filepath.Join(t.TempDir(), "acme", "widgets.git"), work: t.TempDir()}
	g.must("init", "--quiet", "--bare", g.remote)
	g.must("init", "--quiet", "--initial-branch", "main", ".")
	g.commit("base")
	g.must("branch", "legion/work")
	g.must("remote", "add", "origin", g.remote)
	g.must("push", "--quiet", "origin", "main", "legion/work")
	g.must("checkout", "--quiet", "legion/work")
	return g
}

// TestOnlyTheCIFixAgentPushesToTheFixedBranch fails the required job of work, reported on acme/widgets#70 whose
// head branch is legion/work, while the test of work runs, so Dispatch starts a CI fix. Each push runs as an agent's
// does, through the worker image's git wrapper and the real legion binary, which asks Dispatch's
// GET /api/v2/push-locks as the pushing session. During the fix the checker's push to legion/work is refused with a
// reason that names the fix, the checker's push to its own branch goes, and the fix agent's push to legion/work goes.
// Once the fix reports, the lock is gone and the checker's push to legion/work goes.
func TestOnlyTheCIFixAgentPushesToTheFixedBranch(t *testing.T) {
	r := newCIFixRound(t, testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}}), "test")
	checker := r.checkers["test"]
	fixer, checkerSession := r.implementer, checker.Token
	g := newPushLockGit(t, r, map[string]testserver.TourCaller{fixer.Token: fixer, checkerSession: checker}, nil)
	t.Run("Dispatch names the fix's lock and whose it is", func(t *testing.T) {
		for _, tc := range []struct {
			who    string
			caller testserver.TourCaller
			holds  bool
		}{{"the checker", checker, false}, {"the fix agent", fixer, true}, {"a person", testserver.TourPerson("alice"), false}} {
			got := pushLocksOf(t, r, tc.caller)
			if len(got.Locks) != 1 {
				t.Fatalf("%s reads the locks %+v, want the fix's one lock", tc.who, got.Locks)
			}
			lock := got.Locks[0]
			if lock.Repository != apitest.SettlementRepo || lock.Ref != pushLockBranch || lock.Issue != r.Issue.Key || lock.Task != "work" ||
				lock.Attempt != r.fix || lock.Check != "build" || lock.SourceAttempt != r.work || lock.CallerHolds != tc.holds {
				t.Fatalf("%s reads the lock %+v, want %s of %s held by the fix %s of work's %s, with caller_holds %t",
					tc.who, lock, pushLockBranch, apitest.SettlementRepo, r.fix, r.work, tc.holds)
			}
		}
	})
	before := g.remoteAt(pushLockBranch)
	checkerCommit := g.commit("the checker's change")
	t.Run("a: the checker's push to the fixed branch is refused", func(t *testing.T) {
		code, out := g.run(g.wrapper, g.env(checkerSession), "push", "origin", "HEAD:"+pushLockBranch)
		want := fmt.Sprintf("legion git: refused: the CI fix %s (task work of %s, failed check build) holds %s of %s", r.fix, r.Issue.Key, pushLockBranch, apitest.SettlementRepo)
		if code == 0 || !strings.Contains(out, want) {
			t.Fatalf("the checker's push = %d, want a refusal saying %q:\n%s", code, want, out)
		}
		if got := g.remoteAt(pushLockBranch); got != before {
			t.Fatalf("the checker's push moved %s to %s, want %s", pushLockBranch, got, before)
		}
	})
	t.Run("c: the checker's push to its own branch goes", func(t *testing.T) {
		if code, out := g.run(g.wrapper, g.env(checkerSession), "push", "origin", "HEAD:refs/heads/checker/notes"); code != 0 {
			t.Fatalf("the checker's push of its own branch = %d:\n%s", code, out)
		}
		if got := g.remoteAt("refs/heads/checker/notes"); got != checkerCommit {
			t.Fatalf("refs/heads/checker/notes is %q, want %s", got, checkerCommit)
		}
	})
	t.Run("b: the fix agent's push to the fixed branch goes", func(t *testing.T) {
		fixCommit := g.commit("the fix")
		if code, out := g.run(g.wrapper, g.env(fixer.Token), "push", "origin", "HEAD:"+pushLockBranch); code != 0 {
			t.Fatalf("the fix agent's push = %d:\n%s", code, out)
		}
		if got := g.remoteAt(pushLockBranch); got != fixCommit {
			t.Fatalf("the fix agent's push left %s at %q, want %s", pushLockBranch, got, fixCommit)
		}
	})
	t.Run("d: the lock ends when the fix reports", func(t *testing.T) {
		r.ReportFor(t, r.fix, r.fixBinding, r.implementer,
			report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: apitest.LifecycleNextHead, Body: "{}"})
		if got := pushLocksOf(t, r, checker); len(got.Locks) != 0 {
			t.Fatalf("after the fix reported the checker reads the locks %+v, want none", got.Locks)
		}
		after := g.commit("the checker's change after the fix")
		if code, out := g.run(g.wrapper, g.env(checkerSession), "push", "origin", "HEAD:"+pushLockBranch); code != 0 {
			t.Fatalf("the checker's push after the fix reported = %d:\n%s", code, out)
		}
		if got := g.remoteAt(pushLockBranch); got != after {
			t.Fatalf("the checker's push after the fix left %s at %q, want %s", pushLockBranch, got, after)
		}
	})
}

// TestAPushThatReadNoLockBeforeTheFixBeganDoesNotLand reads the push locks as the checker of work while no fix runs,
// and Dispatch starts the CI fix of work after that read and before the checker's push writes legion/work. From the
// moment the fix begins, legion/work must not move for any writer but the fix agent: the checker's push must not land,
// the fix agent's push goes, and the checker's push to a branch of its own goes.
func TestAPushThatReadNoLockBeforeTheFixBeganDoesNotLand(t *testing.T) {
	r := newCIFixRoundBeforeTheFailure(t, testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}}), "test")
	checker := r.checkers["test"]
	fixer, checkerSession := r.implementer, checker.Token
	var atFixStart string
	var g pushLockGit
	var once sync.Once
	g = newPushLockGit(t, r, map[string]testserver.TourCaller{fixer.Token: fixer, checkerSession: checker}, func(session string) {
		if session == checkerSession {
			once.Do(func() {
				r.failTheBuild(t)
				atFixStart = g.remoteAt(pushLockBranch)
			})
		}
	})
	g.commit("the checker's change")
	t.Run("the checker's push that read no lock does not move the branch after the fix began", func(t *testing.T) {
		code, out := g.run(g.wrapper, g.env(checkerSession), "push", "origin", "HEAD:"+pushLockBranch)
		once.Do(func() {})
		if atFixStart == "" {
			t.Fatalf("UNKNOWN: the fix did not begin between the checker's read of the locks and its push (exit %d):\n%s", code, out)
		}
		if got := g.remoteAt(pushLockBranch); got != atFixStart {
			t.Fatalf("the checker's push = %d moved %s from %s, its value when the fix began, to %s:\n%s", code, pushLockBranch, atFixStart, got, out)
		}
	})
	t.Run("the checker's push to its own branch goes", func(t *testing.T) {
		mine := g.commit("the checker's notes")
		if code, out := g.run(g.wrapper, g.env(checkerSession), "push", "origin", "HEAD:refs/heads/checker/notes"); code != 0 {
			t.Fatalf("the checker's push of its own branch = %d:\n%s", code, out)
		}
		if got := g.remoteAt("refs/heads/checker/notes"); got != mine {
			t.Fatalf("refs/heads/checker/notes is %q, want %s", got, mine)
		}
	})
	t.Run("the fix agent's push to the fixed branch goes", func(t *testing.T) {
		fixCommit := g.commit("the fix")
		if code, out := g.run(g.wrapper, g.env(fixer.Token), "push", "origin", "HEAD:"+pushLockBranch); code != 0 {
			t.Fatalf("the fix agent's push = %d:\n%s", code, out)
		}
		if got := g.remoteAt(pushLockBranch); got != fixCommit {
			t.Fatalf("the fix agent's push left %s at %q, want %s", pushLockBranch, got, fixCommit)
		}
	})
}
