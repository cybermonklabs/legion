package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

type appCoverageRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	logs      *logtest.Buffer
	clock     *clocktest.Fake
	reconcile *Reconcile
}

func newAppCoverageRig(t *testing.T, fake *fakeGitHub, defaults ...string) *appCoverageRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	for i, repository := range defaults {
		if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ($1, 'App coverage', 'alice', $2)`,
			fmt.Sprintf("APP%d", i+1), repository); err != nil {
			t.Fatalf("make %s a project's default repository: %v", repository, err)
		}
	}
	client, logs := fake.newTestClient(), &logtest.Buffer{}
	coverage := NewAppCoverage(pool, client, slog.New(slog.NewJSONHandler(logs, nil)))
	passes := clocktest.New(time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC))
	coverage.clock = passes
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the App coverage check logged:\n%s", logs.String())
		}
	})
	return &appCoverageRig{t: t, ctx: ctx, pool: pool, logs: logs, clock: passes,
		reconcile: NewReconcile(pool, client, events.NewBroker(), NewAttributor()).WithAppCoverage(coverage)}
}

func (r *appCoverageRig) lines(msg string) []map[string]any {
	r.t.Helper()
	var found []map[string]any
	for text := range strings.Lines(r.logs.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			r.t.Fatalf("a log line is not JSON: %v\n%s", err, text)
		}
		if fields["msg"] == msg {
			found = append(found, fields)
		}
	}
	return found
}

// A project's default repository the App is installed on nowhere is named at WARN, with the other
// such repositories in one line, and at most once an hour: a pass inside the hour checks nothing,
// and the pass an hour on names it again. A repository the App is on, spelled in another case, is
// not named. The control is a check at every pass, which names it at the second pass too.
func TestAPassNamesAProjectDefaultTheAppIsMissingFromOnceAnHour(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{{id: 1, account: "Acme", repos: []string{"Acme/Widgets"}}}
	r := newAppCoverageRig(t, fake, "acme/widgets", "acme/gone")
	const warning = "dispatch: delivery reconcile skipped a repository it holds no token for"

	r.reconcile.runOnce(r.ctx)

	lines := r.lines(warning)
	if len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || lines[0]["count"] != 1.0 {
		t.Fatalf("the first pass logged %v, want one line naming acme/gone alone", lines)
	}
	r.clock.Advance(AppCheckInterval - time.Second)
	r.reconcile.runOnce(r.ctx)
	if lines := r.lines(warning); len(lines) != 1 {
		t.Fatalf("a pass inside the hour logged the warning again: %v", lines)
	}
	r.clock.Advance(time.Second)
	r.reconcile.runOnce(r.ctx)
	if lines := r.lines(warning); len(lines) != 2 {
		t.Fatalf("the pass an hour on logged %d warnings in all, want two", len(lines))
	}
}

// A suspended installation is skipped without a mint and cannot cover a project
// default. A live installation whose mint fails is instead unreadable, and its
// failure does not prevent the pass from checking other accounts.
func TestAnInstallationWhoseRepositoriesCannotBeReadLeavesTheOthersChecked(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{
		{id: 1, account: "Acme", repos: []string{"Acme/Widgets"}},
		{id: 2, account: "Frozen", suspended: true},
		{id: 3, account: "Broken"},
	}
	refuse := func(message string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, message), http.StatusForbidden)
		}
	}
	fake.handle("POST /app/installations/2/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		t.Error("the pass tried to mint a token for a suspended installation")
		refuse("This installation has been suspended")(w, r)
	})
	fake.handle("POST /app/installations/3/access_tokens", refuse("Resource not accessible by integration"))
	r := newAppCoverageRig(t, fake, "acme/widgets", "acme/gone", "frozen/tools", "broken/tools")
	reads := &readRecorder{}
	r.reconcile.RecordGitHubReads(reads.record)
	const (
		missing    = "dispatch: delivery reconcile skipped a repository it holds no token for"
		suspended  = "dispatch: delivery reconcile skipped a repository whose App installation is suspended"
		unreadable = "dispatch: delivery reconcile did not read the repositories of an App installation"
	)

	r.reconcile.runOnce(r.ctx)

	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed delivery reconcile attempt", got)
	}
	if got[0].failure.Kind != githubreads.Refused {
		t.Errorf("the pass recorded a failure of kind %q, want %q", got[0].failure.Kind, githubreads.Refused)
	}
	cause := got[0].failure.Cause
	if !strings.Contains(cause, "the App installation on Frozen is suspended") || !strings.Contains(cause, "frozen/tools") {
		t.Errorf("the cause was %q, want a suspended installation cause for Frozen and frozen/tools", cause)
	}
	_, missingCause, _ := strings.Cut(cause, "installed on no repository")
	if !strings.Contains(missingCause, "acme/gone") || strings.Contains(strings.ToLower(missingCause), "frozen") {
		t.Errorf("the cause was %q, want only acme/gone named in the missing installation cause", cause)
	}
	if lines := r.lines(missing); len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || lines[0]["count"] != 1.0 {
		t.Errorf("the pass logged %v, want one missing line naming acme/gone alone", lines)
	}
	if lines := r.lines(suspended); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["account"] != "Frozen" || lines[0]["defaults_unchecked"] != "frozen/tools" {
		t.Errorf("the pass logged %v, want one suspended warning naming Frozen and frozen/tools", lines)
	}
	lines := r.lines(unreadable)
	if len(lines) != 1 || lines[0]["installation"] != 3.0 || lines[0]["account"] != "Broken" || lines[0]["defaults_unchecked"] != "broken/tools" {
		t.Fatalf("the pass logged %v, want one unreadable line naming installation 3 on Broken and broken/tools", lines)
	}
	r.clock.Advance(AppCheckInterval - time.Second)
	r.reconcile.runOnce(r.ctx)
	if absent, frozen, unread := r.lines(missing), r.lines(suspended), r.lines(unreadable); len(absent) != 1 || len(frozen) != 1 || len(unread) != 1 {
		t.Fatalf("a pass inside the hour logged %d missing, %d suspended and %d unreadable lines in all, want one each", len(absent), len(frozen), len(unread))
	}
}

// The coverage check ends at its limit of a minute where GitHub does not answer, so the CI repair, which
// the pass runs right after it, starts. GitHub holds the token of the one installation for 20 seconds,
// and the limit is 200 ms here. The control: a check without its limit waits for GitHub.
func TestTheCoverageCheckEndsWhereGitHubDoesNotAnswer(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	fake.installations = []fakeInstallation{{id: 1, account: "Acme", repos: []string{"Acme/Widgets"}}}
	ended := make(chan struct{})
	fake.handle("POST /app/installations/1/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
		}
		http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
	})
	r := newAppCoverageRig(t, fake, "acme/widgets")
	t.Cleanup(func() { close(ended) })
	if limit := r.reconcile.appCoverage.limit; limit != time.Minute {
		t.Errorf("the check's limit is %s, want a minute", limit)
	}
	r.reconcile.appCoverage.limit = 200 * time.Millisecond
	began := time.Now()
	r.reconcile.checkAppCoverage(r.ctx)
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the check took %s, want its limit of 200 ms", took)
	}
	if lines := r.lines("dispatch: delivery reconcile did not read the repositories of an App installation"); len(lines) != 1 {
		t.Errorf("the check logged %v, want one line for the installation that it did not read", lines)
	}
}
