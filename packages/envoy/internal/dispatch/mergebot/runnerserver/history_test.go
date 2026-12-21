package runnerserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/testwait"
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

// resultCheck is the result's check of that id, the zero check where it holds none.
func resultCheck(result runner.Result, id string) runner.CheckResult {
	for _, check := range result.Checks {
		if check.ID == id {
			return check
		}
	}
	return runner.CheckResult{}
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
	result := start(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main))
	if base := resultCheck(result, "base"); result.Verdict != runner.Red || result.Reason != "base" || base.Outcome != runner.Failed || !strings.Contains(base.Detail, "exited 2") {
		t.Fatalf("the run is %s %q with base %s (%s), want red base with the script's exit 2", result.Verdict, result.Reason, base.Outcome, base.Detail)
	}
}

// A request whose base is no ancestor of the commit it tests is red: base.
func TestABaseThatIsNoAncestorIsRedBase(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	later := o.commit(t, "main", main, map[string]string{"later.txt": "later\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	result := start(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, later))
	if base := resultCheck(result, "base"); result.Verdict != runner.Red || result.Reason != "base" || base.Outcome != runner.Failed || !strings.Contains(base.Detail, "is no ancestor of "+staged) {
		t.Fatalf("the run is %s %q with base %s (%s), want red base naming the request's base", result.Verdict, result.Reason, base.Outcome, base.Detail)
	}
}

// Over HTTP, every request of a staging's and of a record run's history carries the request's
// token: each mirror's clone and fetches, a record run's own mirror's too, and their blob fetches;
// and the token reaches no file of the workdir: not a mirror's or a checkout's configuration, not
// a run's record.
func TestTheTokenReachesTheOriginAndNoFile(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	pushed := o.commit(t, "main", main, map[string]string{"main.txt": "pushed\n"})
	req := testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main)
	record := runner.Request{Run: "record", Repo: "owner/name", SHA: pushed, Base: main, Ref: "main", Read: req.Read}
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
	ended := historiesOf(r, req.Run, record.Run)
	before := 0
	for _, run := range []runner.Request{req, record} {
		if _, _, err := r.Start(run); err != nil {
			t.Fatal(err)
		}
		if end := testwait.Receive(t, "the history step of run "+run.Run, ended[run.Run]); !end.passed {
			t.Fatalf("the history step of run %s over HTTP failed: %v %v (%s)", run.Run, end.checks, end.details, end.reason)
		}
		mu.Lock()
		made, without := requests-before, refused
		before = requests
		mu.Unlock()
		if made == 0 || without > 0 {
			t.Fatalf("the history step of run %s made %d requests of the origin, and %d requests so far went without the token", run.Run, made, without)
		}
	}
	for _, secret := range []string{req.Read.Token, want} {
		if holders := filesHolding(t, s.Workdir, secret); len(holders) > 0 {
			t.Fatalf("a credential is in files of the workdir: %q", holders)
		}
	}
}

// filesHolding is each regular file under root that holds secret.
func filesHolding(t *testing.T, root, secret string) []string {
	t.Helper()
	var holders []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(secret)) {
			holders = append(holders, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return holders
}

// releaseOrigin is an origin whose main holds 200 commits, the base script and the scripts that
// dispatch-build-prepare.sh resolve previous runs, and the release tags legion-envoy-v30.11.0, an
// annotated one, at main~150 and legion-envoy-v30.12.0 at main~100, whose commit it answers.
func releaseOrigin(t *testing.T) (origin, string) {
	t.Helper()
	o := newOrigin(t, map[string]string{
		".github/scripts/edited-migrations-base.sh":        script(t, ".github/scripts/edited-migrations-base.sh"),
		"packages/envoy/scripts/dispatch-build-prepare.sh": script(t, "packages/envoy/scripts/dispatch-build-prepare.sh"),
		"packages/envoy/scripts/build-dispatch-build.sh":   script(t, "packages/envoy/scripts/build-dispatch-build.sh"),
	}, 200)
	o.tag(t, "legion-envoy-v30.11.0", "main~150", true)
	return o, o.tag(t, "legion-envoy-v30.12.0", "main~100", false)
}

// resolvePrevious runs dispatch-build-prepare.sh resolve previous as the staging user in p's
// checkout, as a check of p's run would, and answers the release it printed; it fails t where the
// script fails or fetches from origin.
func resolvePrevious(t *testing.T, p *pass) string {
	t.Helper()
	exit, stdout, detail := p.command(testContext(t), "prepare", p.checkout.dir, nil, "bash", "packages/envoy/scripts/dispatch-build-prepare.sh", "resolve", "previous")
	log, err := os.ReadFile(filepath.Join(p.logs, "prepare.log"))
	if err != nil {
		t.Fatal(err)
	}
	if exit != 0 || strings.Contains(string(log), "fetched") {
		t.Fatalf("dispatch-build-prepare.sh resolve previous exited %d (%s), or fetched from origin:\n%s", exit, detail, log)
	}
	return strings.TrimSpace(string(stdout))
}

// The staging's checkout's origin is the server's mirror, which the server fetched before the
// staging's code runs, with every release tag and every file of its commit: a check's own read of
// origin finds nothing to fetch. dispatch-build-prepare.sh resolve previous, run as the staging
// user, resolves the previous release from it with no fetch, and a release tag made upstream after
// the server's fetch stays out of it.
func TestAChecksReadOfOriginFindsNothingToFetch(t *testing.T) {
	o, previous := releaseOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main))
	if !p.history(testContext(t)) {
		t.Fatalf("history failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	later := o.tag(t, "legion-envoy-v30.13.0", "main~10", true)
	if got := resolvePrevious(t, p); got != previous {
		t.Fatalf("dispatch-build-prepare.sh resolve previous printed %q, want %s, the release before the server's fetch; later is %s", got, previous, later)
	}
	if got := runGit(t, r.checkoutDir(), nil, "tag", "--list", "legion-envoy-v30.13.0"); got != "" {
		t.Fatalf("the checkout holds the tag made after the server's fetch: %q", got)
	}
}

// A record run's checkout's origin is the record runs' own mirror, which the server fetched
// before the record run's code runs: a release tag made after the last staging, which the
// staging's mirror lacks, is on it, and dispatch-build-prepare.sh resolve previous, run as the
// staging user in the record checkout, resolves that release with no fetch.
func TestARecordRunsChecksReadTheReleasesOfItsOwnFetch(t *testing.T) {
	o, _ := releaseOrigin(t)
	main := o.tip(t, "main")
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	if p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, staged, main)); !p.history(testContext(t)) {
		t.Fatalf("the staging's history failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	later := o.tag(t, "legion-envoy-v30.13.0", "main~10", true)
	pushed := o.commit(t, "main", main, map[string]string{"main.txt": "pushed\n"})
	p := newTestPass(t, r, runner.Request{Run: "record", Repo: "owner/name", SHA: pushed, Base: main, Ref: "main"})
	if !p.history(testContext(t)) {
		t.Fatalf("the record run's history failed: %v %v (%s)", p.checks, p.details, p.reasonDetail)
	}
	if got := resolvePrevious(t, p); got != later {
		t.Fatalf("dispatch-build-prepare.sh resolve previous in the record checkout printed %q, want %s, the release made after the last staging", got, later)
	}
	if got := runGit(t, r.mirrorDir(), nil, "tag", "--list", "legion-envoy-v30.13.0"); got != "" {
		t.Fatalf("the staging's mirror holds the tag made after the last staging: %q", got)
	}
}

// historyEnd is what a run's history step left: whether it passed, the base it found and each
// check it recorded.
type historyEnd struct {
	passed  bool
	base    string
	checks  map[string]runner.Outcome
	details map[string]string
	reason  string
}

// historiesOf makes r's runs run their history step alone, and answers the channel each run's
// end reaches, by run.
func historiesOf(r *Runner, runs ...string) map[string]chan historyEnd {
	ended := map[string]chan historyEnd{}
	for _, run := range runs {
		ended[run] = make(chan historyEnd, 1)
	}
	r.execute = func(ctx context.Context, rec *record) {
		p := r.newPass(rec)
		passed := p.fresh() == nil && p.history(ctx)
		ended[rec.Request.Run] <- historyEnd{passed: passed, base: p.base, checks: p.checks, details: p.details, reason: p.reasonDetail}
	}
	return ended
}

// A record run of main never makes a staging wait: on a volume where no staging has run yet, a
// record run whose base script holds its history step, and a staging started after it, which ends
// its own history step while the record run's is still held.
func TestARecordRunsHistoryMakesNoStagingWait(t *testing.T) {
	o := historyOrigin(t)
	main := o.tip(t, "main")
	hold := t.TempDir()
	held, release := filepath.Join(hold, "held"), filepath.Join(hold, "release")
	holding := strings.Replace(script(t, ".github/scripts/edited-migrations-base.sh"), "\n",
		"\n: > '"+held+"'\nuntil [ -e '"+release+"' ]; do sleep 0.05; done\n", 1)
	pushed := o.commit(t, "main", main, map[string]string{".github/scripts/edited-migrations-base.sh": holding})
	staged := o.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	r := openRunner(t, testSettings(t, o, "/bin/false"))
	// Runs before openRunner's Close, which would otherwise wait for the held script's kill.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	ended := historiesOf(r, "record", "staging")
	if _, _, err := r.Start(runner.Request{Run: "record", Repo: "owner/name", SHA: pushed, Base: main, Ref: "main", Read: runner.ReadAccess{Token: "token-that-must-not-leak", Permissions: map[string]string{"contents": "read"}}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the record run's base script to hold its history step", func() bool {
		select {
		case end := <-ended["record"]:
			t.Fatalf("the record run's history step ended before its base script held it: %+v", end)
		default:
		}
		_, err := os.Stat(held)
		return err == nil
	})
	if _, _, err := r.Start(testRequest("staging", "automation/merge-bot-run", stagingA, 1, staged, main)); err != nil {
		t.Fatal(err)
	}
	var staging historyEnd
	testwait.Eventually(t, "the staging's history step to end while the record run's is held", func() bool {
		select {
		case staging = <-ended["staging"]:
			return true
		default:
			return false
		}
	})
	select {
	case end := <-ended["record"]:
		t.Fatalf("the record run's history step ended before the test released it: %+v", end)
	default:
	}
	if !staging.passed || staging.base != main {
		t.Fatalf("the staging's history step is %v with base %q (%v %v %s), want passed with main %s", staging.passed, staging.base, staging.checks, staging.details, staging.reason, main)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	record := testwait.Receive(t, "the record run's history step to end once released", ended["record"])
	if !record.passed || record.base != main {
		t.Fatalf("the record run's history step is %v with base %q (%v %v %s), want passed with main %s", record.passed, record.base, record.checks, record.details, record.reason, main)
	}
}
