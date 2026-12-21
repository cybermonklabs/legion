package runnerserver

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// historyOrigin is an origin whose main holds 200 commits and the repository's own base script.
func historyOrigin(t *testing.T) origin {
	t.Helper()
	return newOrigin(t, map[string]string{".github/scripts/edited-migrations-base.sh": script(t, ".github/scripts/edited-migrations-base.sh")}, 200)
}

func inPackObjects(t *testing.T, dir string) int {
	t.Helper()
	for line := range strings.Lines(runGit(t, dir, nil, "count-objects", "-v")) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "in-pack: "); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatal("git count-objects -v printed no in-pack count")
	return 0
}

// From an empty workdir the runner makes a partial clone of the whole history, never a shallow
// one; the base script prints the merge base with main on both ref shapes, a chained staging's
// too; and a second request in the same workdir fetches only the new objects.
func TestHistoryIsWholeAndTheBaseIsTheMergeBaseWithMain(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	first := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	chained := o.commit(t, "automation/merge-bot/"+stagingB+"/1", first, map[string]string{"b.txt": "b\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	ctx := testContext(t)

	p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, first, main))
	if !p.history(ctx) {
		t.Fatalf("history of the staging on main failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	dir := r.checkoutDir()
	if got := runGit(t, dir, nil, "rev-parse", "--is-shallow-repository"); got != "false" {
		t.Fatalf("git rev-parse --is-shallow-repository printed %q, want false", got)
	}
	if got := runGit(t, dir, nil, "config", "remote.origin.partialclonefilter"); got != "blob:none" {
		t.Fatalf("the clone's filter is %q, want blob:none", got)
	}
	if got := runGit(t, dir, nil, "rev-list", "--count", "HEAD"); got != "201" {
		t.Fatalf("the checkout's HEAD holds %s commits, want all 201", got)
	}
	if got := runGit(t, dir, nil, "rev-parse", "HEAD"); got != first {
		t.Fatalf("HEAD is %s, want %s", got, first)
	}
	if p.base != main || p.checks["base"] != runner.Passed {
		t.Fatalf("the base of the staging on main is %q (%s), want main %s", p.base, p.checks["base"], main)
	}

	before := inPackObjects(t, dir)
	p = newTestPass(t, r, testRequest("run-b", "automation/merge-bot", stagingB, 1, chained, first))
	if !p.history(ctx) {
		t.Fatalf("history of the chained staging failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	if p.base != main {
		t.Fatalf("the chained staging's base is %s, want its merge base with main %s", p.base, main)
	}
	if ok, err := p.checkout.isAncestor(ctx, p.base, p.req.Base); err != nil || !ok {
		t.Fatalf("the script's base %s is no ancestor of the request's base %s: %v", p.base, p.req.Base, err)
	}
	if fetched := inPackObjects(t, dir) - before; fetched <= 0 || fetched > 10 {
		t.Fatalf("the second request added %d objects to the clone's packs, want only the chained staging's few new ones (the history holds %d)", fetched, before)
	}
}

// A workdir cloned with --depth=1 makes the base script exit 2 and the run red: base.
func TestAShallowCheckoutIsRedBase(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	s := testSettings(t, o, "/bin/false")
	dir := filepath.Join(s.Workdir, s.Arch, "checkout")
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, s.Workdir, nil, "clone", "--quiet", "--depth=1", "--no-checkout", o.url()+"/"+o.repo+".git", dir)
	r := openRunner(t, s)
	p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main))
	if p.history(testContext(t)) {
		t.Fatal("history of a shallow checkout passed")
	}
	if p.checks["base"] != runner.Failed || !strings.Contains(p.details["base"], "exited 2") {
		t.Fatalf("base is %s (%s), want failed with the script's exit 2", p.checks["base"], p.details["base"])
	}
	if verdict, reason := verdictOf(verdictInput{Arches: []string{s.Arch}, Evidence: runner.RunnerEvidence{Checks: p.checks}, Bound: s.RunBound}); verdict != runner.Red || reason != "base" {
		t.Fatalf("the run is %s %q, want red base", verdict, reason)
	}
}

// A request whose base is no ancestor of the commit it tests is red: base.
func TestABaseThatIsNoAncestorIsRedBase(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	later := o.commit(t, "main", main, map[string]string{"later.txt": "later\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, later))
	if p.history(testContext(t)) {
		t.Fatal("history passed with a base that is no ancestor of the commit")
	}
	if p.checks["base"] != runner.Failed || !strings.Contains(p.details["base"], "is no ancestor of "+staged) {
		t.Fatalf("base is %s (%s), want failed naming the request's base", p.checks["base"], p.details["base"])
	}
}

// Over HTTP, every request of the clone, the fetches and the checkout's blob fetch carries the
// request's token, and the token reaches no file of the workdir: not the clone's configuration,
// not the run's record.
func TestTheTokenReachesTheOriginAndNoFile(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+req.Read.Token))
	backend := strings.TrimSpace(runGit(t, o.root, nil, "--exec-path")) + "/git-http-backend"
	var mu sync.Mutex
	var requests, refused int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		if r.Header.Get("Authorization") != want {
			refused++
			mu.Unlock()
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		mu.Unlock()
		(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + o.root, "GIT_HTTP_EXPORT_ALL=1"}}).ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	s := testSettings(t, o, "/bin/false")
	s.Origin = server.URL
	r := openRunner(t, s)
	var p *pass
	r.execute = func(ctx context.Context, rec *record) {
		p = r.newPass(rec)
		if err := p.fresh(); err == nil {
			p.history(ctx)
		}
	}
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	mu.Lock()
	seen, without := requests, refused
	mu.Unlock()
	if seen == 0 || without > 0 {
		t.Fatalf("the origin saw %d requests, %d of them without the token", seen, without)
	}
	if p.checks["base"] != runner.Passed {
		t.Fatalf("history over HTTP failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	for _, secret := range []string{req.Read.Token, want} {
		if out, err := exec.Command("grep", "-rlF", secret, s.Workdir).CombinedOutput(); err == nil || len(out) > 0 {
			t.Fatalf("a credential is in files of the workdir:\n%s", out)
		}
	}
}
