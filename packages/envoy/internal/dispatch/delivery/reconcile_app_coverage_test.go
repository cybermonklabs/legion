package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	coverageMissing    = "dispatch delivery: the App is installed on no repository a project defaults to"
	coverageSuspended  = "dispatch delivery: the App installation on a repository a project defaults to is suspended"
	coverageUnreadable = "dispatch delivery: the App coverage check did not read the repositories of an App installation"
	coverageOwner      = "Acme"
	coverageRepository = coverageOwner + "/Widgets"
)

var coverageStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

type coverageRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	github    *coverageGitHub
	limits    *ratelimit.Store
	logs      *logtest.Buffer
	clock     *coverageClock
	reads     *readRecorder
	reconcile *Reconcile
}

type coverageClock struct {
	clock.Clock
	at time.Time
}

func (c *coverageClock) Now() time.Time { return c.at }

func newCoverageRig(t *testing.T) *coverageRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	rig := &coverageRig{
		t:      t,
		ctx:    ctx,
		pool:   pool,
		github: newCoverageGitHub(t),
		limits: ratelimit.New(pool),
		logs:   &logtest.Buffer{},
		clock:  &coverageClock{Clock: clock.Real(), at: coverageStart},
		reads:  &readRecorder{},
	}
	rig.reconcile = NewReconcile(pool, rig.github.client(rig.limits), events.NewBroker(), NewAttributor())
	rig.reconcile.log = slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rig.reconcile.clock = rig.clock
	rig.reconcile.RecordGitHubReads(rig.reads.record)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the delivery reconcile logged:\n%s", rig.logs.String())
		}
	})
	return rig
}

func (r *coverageRig) pass() {
	r.t.Helper()
	r.reconcile.runOnce(r.ctx)
}

func (r *coverageRig) advance(by time.Duration) {
	r.clock.at = r.clock.at.Add(by)
}

func (r *coverageRig) freshClient() {
	r.reconcile.github = r.github.client(r.limits)
}

func (r *coverageRig) projectDefault(repository string) {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from projects`).Scan(&count); err != nil {
		r.t.Fatalf("count the projects: %v", err)
	}
	if _, err := r.pool.Exec(r.ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, 'App coverage', 'alice', $2)
	`, fmt.Sprintf("COV%d", count+1), repository); err != nil {
		r.t.Fatalf("make %s a project's default repository: %v", repository, err)
	}
}

func (r *coverageRig) lines(msg string) []map[string]any {
	r.t.Helper()
	var found []map[string]any
	for _, text := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		if text == "" {
			continue
		}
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

func coverageNumber(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the line has no number %s: %v", field, line)
	}
	return int(value)
}

type coverageInstallation struct {
	account   string
	suspended bool
}

type coverageGitHub struct {
	t   *testing.T
	mux *http.ServeMux

	mu         sync.Mutex
	mints      int
	repos      []string
	requests   []string
	unmintable map[int64]coverageInstallation
}

func newCoverageGitHub(t *testing.T) *coverageGitHub {
	t.Helper()
	f := &coverageGitHub{t: t, mux: http.NewServeMux(), unmintable: map[int64]coverageInstallation{}}
	f.mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		unmintable := maps.Clone(f.unmintable)
		f.mu.Unlock()
		if r.URL.Query().Get("page") != "1" {
			f.encode(w, []any{})
			return
		}
		permissions := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
		installations := []any{map[string]any{
			"id": 1, "app_id": 1, "app_slug": "app-coverage-test", "account": map[string]any{"login": coverageOwner}, "permissions": permissions,
		}}
		for _, id := range slices.Sorted(maps.Keys(unmintable)) {
			entry := map[string]any{
				"id": id, "app_id": 1, "app_slug": "app-coverage-test", "account": map[string]any{"login": unmintable[id].account}, "permissions": permissions,
			}
			if unmintable[id].suspended {
				entry["suspended_at"] = "2026-11-30T00:00:00Z"
			}
			installations = append(installations, entry)
		}
		f.encode(w, installations)
	})
	f.mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		f.mu.Lock()
		installation, refused := f.unmintable[id]
		f.mints++
		token := fmt.Sprintf("ghs_fake_%d_%d", id, f.mints)
		f.mu.Unlock()
		if refused {
			message := "Resource not accessible by integration"
			if installation.suspended {
				message = "This installation has been suspended"
			}
			http.Error(w, fmt.Sprintf(`{"message":%q}`, message), http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		f.encode(w, map[string]any{
			"token": token, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano),
			"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"},
		})
	})
	f.mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		var repositories []any
		for _, name := range f.repos {
			repositories = append(repositories, map[string]any{"full_name": name})
		}
		f.mu.Unlock()
		if r.URL.Query().Get("page") != "1" {
			repositories = nil
		}
		f.encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	return f
}

func (f *coverageGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
	f.mux.ServeHTTP(w, r)
}

func (f *coverageGitHub) encode(w http.ResponseWriter, payload any) {
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		f.t.Errorf("encode an answer: %v", err)
	}
}

func (f *coverageGitHub) client(limits githubapp.Limits) *githubapp.Client {
	f.t.Helper()
	_, text := githubtest.Key(f.t)
	base := githubtest.Server(f.t, githubtest.Spec{Handle: f.serve})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.appcoverage", PEM: text}, base,
		githubapp.WithLimits(limits), githubapp.WithRateLimitClock(clocktest.New(coverageStart)),
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(f.t)))
	if err != nil {
		f.t.Fatalf("new client: %v", err)
	}
	if client == nil {
		f.t.Fatal("new client: got nil for a configured app")
	}
	return client
}

func (f *coverageGitHub) install(repository string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos = append(f.repos, repository)
}

func (f *coverageGitHub) refuseInstallationMint(id int64, account string, suspended bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unmintable[id] = coverageInstallation{account, suspended}
}

func (f *coverageGitHub) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// A project's default repository the App is installed on nowhere is named at WARN, with the other
// such repositories in one line, and at most once an hour: a pass inside the hour checks nothing,
// and the pass an hour on names it again. A repository the App is on, spelled in another case, is
// not named. The control is a check at every pass, which names it at the second pass too.
func TestAPassNamesAProjectDefaultTheAppIsMissingFromOnceAnHour(t *testing.T) {
	t.Parallel()
	rig := newCoverageRig(t)
	rig.github.install(coverageRepository)
	rig.projectDefault("acme/widgets")
	rig.projectDefault("acme/gone")

	rig.pass()

	lines := rig.lines(coverageMissing)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["repositories_without_app"] != "acme/gone" || coverageNumber(t, lines[0], "count") != 1 {
		t.Fatalf("the first pass logged %v, want one WARN naming acme/gone alone", lines)
	}
	rig.advance(AppCheckInterval - time.Second)
	rig.pass()
	if lines := rig.lines(coverageMissing); len(lines) != 1 {
		t.Fatalf("a pass inside the hour logged the warning again: %v", lines)
	}
	rig.advance(time.Second)
	rig.pass()
	if lines := rig.lines(coverageMissing); len(lines) != 2 {
		t.Fatalf("the pass an hour on logged %d warnings in all, want two", len(lines))
	}
}

// A suspended installation is skipped without a mint and cannot cover a project
// default. A live installation whose mint fails is instead unreadable, and its
// failure does not prevent the pass from checking other accounts.
func TestAnInstallationWhoseRepositoriesCannotBeReadLeavesTheOthersChecked(t *testing.T) {
	t.Parallel()
	rig := newCoverageRig(t)
	rig.github.install(coverageRepository)
	rig.github.refuseInstallationMint(2, "Frozen", true)
	rig.github.refuseInstallationMint(3, "Broken", false)
	rig.projectDefault("acme/widgets")
	rig.projectDefault("acme/gone")
	rig.projectDefault("frozen/tools")
	rig.projectDefault("broken/tools")

	rig.pass()

	got := rig.reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded {
		t.Fatalf("the pass recorded %+v, want one failed delivery reconcile attempt", got)
	}
	cause := got[0].cause
	if !strings.Contains(cause, "the App installation on Frozen is suspended") || !strings.Contains(cause, "frozen/tools") {
		t.Errorf("the cause was %q, want a suspended installation cause for Frozen and frozen/tools", cause)
	}
	_, missingCause, _ := strings.Cut(cause, "installed on no repository")
	if !strings.Contains(missingCause, "acme/gone") || strings.Contains(strings.ToLower(missingCause), "frozen") {
		t.Errorf("the cause was %q, want only acme/gone named in the missing installation cause", cause)
	}
	if lines := rig.lines(coverageMissing); len(lines) != 1 || lines[0]["repositories_without_app"] != "acme/gone" || coverageNumber(t, lines[0], "count") != 1 {
		t.Errorf("the pass logged %v, want one missing line naming acme/gone alone", lines)
	}
	if lines := rig.lines(coverageSuspended); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["account"] != "Frozen" || lines[0]["defaults_unchecked"] != "frozen/tools" {
		t.Errorf("the pass logged %v, want one suspended warning naming Frozen and frozen/tools", lines)
	}
	lines := rig.lines(coverageUnreadable)
	if len(lines) != 1 || coverageNumber(t, lines[0], "installation") != 3 || lines[0]["account"] != "Broken" || lines[0]["defaults_unchecked"] != "broken/tools" {
		t.Fatalf("the pass logged %v, want one unreadable line naming installation 3 on Broken and broken/tools", lines)
	}
	if minted := slices.Contains(rig.github.received(), "POST /app/installations/2/access_tokens"); minted {
		t.Fatalf("the pass tried to mint a token for a suspended installation: %v", rig.github.received())
	}
	rig.advance(AppCheckInterval - time.Second)
	rig.pass()
	if absent, frozen, unread := rig.lines(coverageMissing), rig.lines(coverageSuspended), rig.lines(coverageUnreadable); len(absent) != 1 || len(frozen) != 1 || len(unread) != 1 {
		t.Fatalf("a pass inside the hour logged %d missing, %d suspended and %d unreadable lines in all, want one each", len(absent), len(frozen), len(unread))
	}
}

// A project's default repository that no installation covers gives one WARN and the failure that
// GET /healthz reports as github.delivery_reconcile: the pass's attempt, failed, its cause naming
// the repository. The next pass inside the hour sends GitHub nothing, though its client holds no
// cached installation list, as a client past its ten-minute cache would not; the pass an hour on,
// on such a client, lists the installations again, which shows the count sees the check's reads.
func TestADefaultRepositoryNoInstallationCoversIsAFailureOfThePassAndIsNotReadAgainInsideTheHour(t *testing.T) {
	t.Parallel()
	rig := newCoverageRig(t)
	rig.github.install(coverageRepository)
	rig.projectDefault("acme/widgets")
	rig.projectDefault("gone/widgets")

	rig.pass()

	if lines := rig.lines(coverageMissing); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["repositories_without_app"] != "gone/widgets" {
		t.Fatalf("the first pass logged %v, want one WARN naming gone/widgets", lines)
	}
	got := rig.reads.take()
	if len(got) != 1 || got[0].read != githubreads.DeliveryReconcile || got[0].succeeded ||
		!strings.Contains(got[0].cause, "the App is installed on no repository of gone/widgets, which a project defaults to") {
		t.Fatalf("the first pass recorded %+v, want one failed delivery reconcile attempt whose cause names gone/widgets", got)
	}
	if listed := slices.Contains(rig.github.received(), "GET /app/installations"); !listed {
		t.Fatalf("the first pass sent %v, want a listing of the App's installations", rig.github.received())
	}

	rig.freshClient()
	sent := len(rig.github.received())
	rig.advance(AppCheckInterval - time.Second)
	rig.pass()
	if again := rig.github.received()[sent:]; len(again) != 0 {
		t.Fatalf("a pass inside the hour sent GitHub %v, want nothing", again)
	}
	if got := rig.reads.take(); len(got) != 0 {
		t.Fatalf("a pass inside the hour recorded %+v, want no attempt: it sent nothing and failed nothing", got)
	}

	rig.advance(time.Second)
	rig.pass()
	if again := rig.github.received()[sent:]; !slices.Contains(again, "GET /app/installations") {
		t.Fatalf("the pass an hour on sent GitHub %v, want a listing of the App's installations", again)
	}
	if lines := rig.lines(coverageMissing); len(lines) != 2 {
		t.Fatalf("the pass an hour on logged %d warnings in all, want two", len(lines))
	}
}
