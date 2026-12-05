package delivery

// The rules observation's producer (dispatch://INFRA-7889, R5): at each rules read of a
// repository named to the window, the reconcile records in merge_window_rules_observations
// whether a rule requires the merge-window check on the window's trunk and the App it binds it to,
// with the read's time; a failed read records the repository unread. The answers the fake GitHub
// gives are GitHub's own, captured read-only (testdata/window_rules_*.json, F1 to F6 of the plan),
// or made from one of them where no captured answer holds what a row needs. The tests need
// DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// rulesCapture is one captured answer of GitHub to a rules read: its status, the headers the
// reconcile reads (ETag, Link) and its body, null for a 304.
type rulesCapture struct {
	Status   int               `json:"status"`
	Headers  map[string]string `json:"headers"`
	Response json.RawMessage   `json:"response"`
}

// windowRulesCapture is testdata/window_rules_<name>.json.
func windowRulesCapture(t *testing.T, name string) rulesCapture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "window_rules_"+name+".json"))
	if err != nil {
		t.Fatalf("read the captured rules answer %s: %v", name, err)
	}
	var capture rulesCapture
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatalf("decode the captured rules answer %s: %v", name, err)
	}
	return capture
}

// rulesWithWindowCheck is F1's answer with its first required_status_checks entry turned into the
// merge-window check: bound to app, or with integration_id left out where app is nil, as F3, the
// schema GitHub publishes for an entry, allows. F1's entries are GitHub's own shape of a bound
// required check; no captured ruleset requires merge-window yet.
func rulesWithWindowCheck(t *testing.T, f1 rulesCapture, app *int64) json.RawMessage {
	t.Helper()
	var rules []map[string]any
	if err := json.Unmarshal(f1.Response, &rules); err != nil {
		t.Fatalf("decode F1: %v", err)
	}
	for _, rule := range rules {
		if rule["type"] != "required_status_checks" {
			continue
		}
		entries := rule["parameters"].(map[string]any)["required_status_checks"].([]any)
		entry := entries[0].(map[string]any)
		if _, bound := entry["integration_id"]; !bound {
			t.Fatalf("F1's first required check entry %v names no App, so it is not the bound shape", entry)
		}
		entry["context"] = mergewindow.CheckRunName
		delete(entry, "integration_id")
		if app != nil {
			entry["integration_id"] = *app
		}
		body, err := json.Marshal(rules)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	t.Fatal("F1 holds no required_status_checks rule")
	return nil
}

// windowCheckRule is one required_status_checks rule that requires merge-window, bound to app or,
// where app is 0, to none, in F1's shape.
func windowCheckRule(app int64) map[string]any {
	entry := map[string]any{"context": mergewindow.CheckRunName}
	if app != 0 {
		entry["integration_id"] = app
	}
	return map[string]any{"type": "required_status_checks", "ruleset_source_type": "Repository", "ruleset_source": "acme/widgets", "ruleset_id": 1,
		"parameters": map[string]any{"strict_required_status_checks_policy": false, "do_not_enforce_on_create": false, "required_status_checks": []any{entry}}}
}

// rulesAnswers serves a repository's rules reads, one answer after another, the last one again
// for every later read, and records the validator each read sent.
type rulesAnswers struct {
	mu      sync.Mutex
	answers []rulesAnswer
	sent    []string
}

// rulesAnswer is one answer of the fake to a rules read: status, headers, and body, and its
// second page where the Link it carries names one.
type rulesAnswer struct {
	status  int
	headers map[string]string
	body    json.RawMessage
	next    json.RawMessage
}

func capturedAnswer(capture rulesCapture) rulesAnswer {
	answer := rulesAnswer{status: capture.Status, headers: capture.Headers, body: capture.Response}
	if string(answer.body) == "null" {
		answer.body = nil
	}
	return answer
}

func (a *rulesAnswers) set(answers ...rulesAnswer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers = answers
}

func (a *rulesAnswers) validators() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.sent)
}

func (a *rulesAnswers) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if r.URL.Query().Get("page") == "2" {
		next := a.answers[0].next
		a.mu.Unlock()
		_, _ = w.Write(next)
		return
	}
	a.sent = append(a.sent, r.Header.Get("If-None-Match"))
	answer := a.answers[0]
	if len(a.answers) > 1 {
		a.answers = a.answers[1:]
	}
	a.mu.Unlock()
	for name, value := range answer.headers {
		if name == "Link" {
			// The captured Link names GitHub's host; the read follows the fake's own.
			githubtest.LinkNextPage(w, r, 2)
			continue
		}
		w.Header().Set(name, value)
	}
	w.WriteHeader(answer.status)
	_, _ = w.Write(answer.body)
}

// rulesRow is one repository's row of merge_window_rules_observations.
type rulesRow struct {
	trunk, unread, writerRevision string
	known, required               bool
	integration, writerApp        int64
	observedAt, writerSeenAt      *time.Time
}

// rulesRows is every row of merge_window_rules_observations, by repository.
func rulesRows(t *testing.T, r *WindowReconcile) map[string]rulesRow {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `
		select repo, trunk, known, unread, required_check, integration_id, observed_at,
			writer_app_id, writer_revision, writer_seen_at
		from merge_window_rules_observations`)
	if err != nil {
		t.Fatalf("read the rules observations: %v", err)
	}
	got := map[string]rulesRow{}
	var repo string
	var row rulesRow
	if _, err := pgx.ForEachRow(rows, []any{&repo, &row.trunk, &row.known, &row.unread, &row.required, &row.integration, &row.observedAt,
		&row.writerApp, &row.writerRevision, &row.writerSeenAt}, func() error {
		got[repo] = row
		return nil
	}); err != nil {
		t.Fatalf("read the rules observations: %v", err)
	}
	return got
}

// readsAt sets the reconcile's clock, which times its reads, to a moment the test moves.
func readsAt(r *WindowReconcile, moment *time.Time) {
	r.now = func() time.Time { return *moment }
}

// requireRulesRow fails the test unless repo's row holds want's rules half, read at observed.
func requireRulesRow(t *testing.T, step string, rows map[string]rulesRow, repo string, want rulesRow, observed time.Time) {
	t.Helper()
	got, ok := rows[repo]
	if !ok {
		t.Fatalf("%s: no rules observation of %s", step, repo)
	}
	if got.observedAt == nil || !got.observedAt.Equal(observed) {
		t.Fatalf("%s: %s observed at %v, want the read's time %v", step, repo, got.observedAt, observed)
	}
	got.observedAt, got.writerSeenAt, got.writerApp, got.writerRevision = nil, nil, 0, ""
	if got.unread != "" && want.unread != "" && strings.Contains(got.unread, want.unread) {
		got.unread = want.unread
	}
	if got != want {
		t.Fatalf("%s: %s's rules observation is %+v, want %+v", step, repo, got, want)
	}
}

// Each repository named to the window gets one row at each pass, of the trunk the pass read
// (refs/heads/ and the default branch): whether a rule requires merge-window there and the App it
// binds it to. acme/widgets answers F1 with merge-window in its first entry, bound to F1's App;
// acme/gadgets answers F4's first page, whose Link leads to a page that requires merge-window with
// no App (F3's shape). Then the answers as captured: F1 requires no merge-window, F2 holds no rule
// at all. Where several rules require merge-window, the row holds the writer's App where any rule
// binds it, else the first bound App, else 0. acme/other, which the window does not name, gets no
// row, and GitHub is never asked its rules.
func TestRulesObservationRecordsTheTrunksRules(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/gadgets")
	moment := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	readsAt(r, &moment)
	f1, f4, f2 := windowRulesCapture(t, "bound"), windowRulesCapture(t, "first_of_pages"), windowRulesCapture(t, "none")
	if f4.Headers["Link"] == "" || !strings.Contains(f4.Headers["Link"], `rel="next"`) {
		t.Fatalf("F4 names no next page: %v", f4.Headers)
	}
	f1App := int64(15368)
	widgets, gadgets := &rulesAnswers{}, &rulesAnswers{}
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", widgets.serve)
	fake.app.handle("GET /repos/acme/gadgets/rules/branches/main", gadgets.serve)
	fake.app.handle("GET /repos/acme/other/rules/branches/main", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	unbound, err := json.Marshal([]any{windowCheckRule(0)})
	if err != nil {
		t.Fatal(err)
	}
	widgets.set(rulesAnswer{status: http.StatusOK, body: rulesWithWindowCheck(t, f1, &f1App)})
	paged := capturedAnswer(f4)
	paged.next = unbound
	gadgets.set(paged)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	rows := rulesRows(t, r)
	requireRulesRow(t, "the first pass", rows, "acme/widgets", rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: f1App}, moment)
	requireRulesRow(t, "the first pass", rows, "acme/gadgets", rulesRow{trunk: "refs/heads/main", known: true, required: true}, moment)
	if len(rows) != 2 {
		t.Fatalf("the first pass wrote the rows of %v, want acme/widgets and acme/gadgets alone", slices.Sorted(maps.Keys(rows)))
	}

	// The captured answers as they are: F1 requires ci-ok and pr-title but no merge-window, and
	// F2 is a branch no rule targets.
	moment = moment.Add(5 * time.Minute)
	widgets.set(capturedAnswer(f1))
	gadgets.set(capturedAnswer(f2))
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass of the captured answers: %v", err)
	}
	rows = rulesRows(t, r)
	requireRulesRow(t, "F1 as captured", rows, "acme/widgets", rulesRow{trunk: "refs/heads/main", known: true}, moment)
	requireRulesRow(t, "F2 as captured", rows, "acme/gadgets", rulesRow{trunk: "refs/heads/main", known: true}, moment)

	// Several rules require merge-window: the first binds App 99, the second the writer's App,
	// 15368, and a third none.
	several, err := json.Marshal([]any{windowCheckRule(99), windowCheckRule(0), windowCheckRule(f1App)})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name      string
		writerApp int64
		rules     json.RawMessage
		want      int64
	}{
		{name: "no writer recorded: the first bound App", rules: several, want: 99},
		{name: "the writer's App among them", writerApp: f1App, rules: several, want: f1App},
		{name: "the writer's App bound by none: the first bound App", writerApp: 7, rules: several, want: 99},
		{name: "none bound", writerApp: f1App, rules: unbound, want: 0},
	} {
		if _, err := r.pool.Exec(t.Context(), `update merge_window_rules_observations set writer_app_id = $1 where repo = 'acme/widgets'`, step.writerApp); err != nil {
			t.Fatal(err)
		}
		moment = moment.Add(5 * time.Minute)
		widgets.set(rulesAnswer{status: http.StatusOK, body: step.rules})
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		requireRulesRow(t, step.name, rulesRows(t, r), "acme/widgets", rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: step.want}, moment)
	}
}

// A rules read that fails records the repository unread at once, naming the failure, and keeps
// none of the facts the read before it recorded: here GitHub's 404 (F6) after a read that found
// merge-window required and bound. The pass fails, so merge_window_repositories keeps the time of
// the last complete read.
func TestRulesObservationFailedReadIsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	moment := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	readsAt(r, &moment)
	f1, f6 := windowRulesCapture(t, "bound"), windowRulesCapture(t, "refused")
	app := int64(15368)
	widgets := &rulesAnswers{}
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", widgets.serve)
	widgets.set(rulesAnswer{status: http.StatusOK, body: rulesWithWindowCheck(t, f1, &app)})
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	requireRulesRow(t, "the read that answered", rulesRows(t, r), "acme/widgets", rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: app}, moment)
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil {
		t.Fatalf("the repository after the first pass: %+v, %v", read.Repository, err)
	}

	moment = moment.Add(5 * time.Minute)
	widgets.set(capturedAnswer(f6))
	if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("the pass whose rules read GitHub refused answered %v, want its 404", err)
	}
	requireRulesRow(t, "the refused read", rulesRows(t, r), "acme/widgets", rulesRow{trunk: "refs/heads/main", unread: "404"}, moment)
	reread, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || reread.Repository == nil || !reread.Repository.ReadAt.Equal(read.Repository.ReadAt) {
		t.Fatalf("the failed pass moved the last complete read: %+v, %v; want read_at %v", reread.Repository, err, read.Repository.ReadAt)
	}
	coverage := mergewindow.CoverageAt(t.Context(), NewWindowRulesSource(r.pool, nil), NewWindowRulesSource(r.pool, nil), "acme/widgets", time.Now())
	if coverage != (mergewindow.Coverage{Reason: mergewindow.CoverageUnread}) {
		t.Fatalf("after the refused read the window's coverage is %+v, want unread", coverage)
	}
}

// A rules read GitHub answers 304 Not Modified (F5) to the validator of the read before it (F1's
// ETag) keeps that read's facts and records the new read's time, so a confirming read keeps the
// observation fresh.
func TestRulesObservationNotModifiedKeepsTheFacts(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	moment := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	readsAt(r, &moment)
	f1, f5 := windowRulesCapture(t, "bound"), windowRulesCapture(t, "not_modified")
	if f5.Status != http.StatusNotModified || f1.Headers["ETag"] == "" {
		t.Fatalf("F5 answered %d and F1 names the validator %q; want a 304 to F1's ETag", f5.Status, f1.Headers["ETag"])
	}
	app := int64(15368)
	widgets := &rulesAnswers{}
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", widgets.serve)
	first := rulesAnswer{status: http.StatusOK, headers: f1.Headers, body: rulesWithWindowCheck(t, f1, &app)}
	widgets.set(first, capturedAnswer(f5))
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	want := rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: app}
	requireRulesRow(t, "the read that answered 200", rulesRows(t, r), "acme/widgets", want, moment)

	moment = moment.Add(5 * time.Minute)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass GitHub answered 304: %v", err)
	}
	if sent := widgets.validators(); !slices.Equal(sent, []string{"", f1.Headers["ETag"]}) {
		t.Fatalf("the reads sent the validators %q, want none and then F1's %q", sent, f1.Headers["ETag"])
	}
	requireRulesRow(t, "the read that answered 304", rulesRows(t, r), "acme/widgets", want, moment)
}

// With no repository named to the window the reconcile reads nothing from GitHub and records no
// observation, so the window's coverage of every repository is unread, and the API refuses every
// nonempty merge order (api's TestMergeOrderRequiresEnforcedWindow, "a repository the window does
// not name" and "no observation").
func TestRulesObservationReadsNothingWithNoRepository(t *testing.T) {
	t.Parallel()
	named, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	r := NewWindowReconcile(named.pool, named.github, &windowTestCI{present: true}, nil, nil)
	before := fake.requests.Load()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("a pass of no repository: %v", err)
	}
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("a refresh of no repository: %v", err)
	}
	if asked := fake.requests.Load() - before; asked != 0 {
		t.Fatalf("a reconcile of no repository asked GitHub %d times, want never", asked)
	}
	if rows := rulesRows(t, r); len(rows) != 0 {
		t.Fatalf("a reconcile of no repository recorded %+v, want no observation", rows)
	}
	source := NewWindowRulesSource(r.pool, nil)
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		observation, err := source.Rules(t.Context(), repo)
		if err != nil || observation != (mergewindow.RulesObservation{}) {
			t.Fatalf("the observation of %s is %+v, %v; want none", repo, observation, err)
		}
		if coverage := mergewindow.CoverageAt(t.Context(), source, source, repo, time.Now()); coverage.Enforced || coverage.Reason != mergewindow.CoverageUnread {
			t.Fatalf("the coverage of %s is %+v, want unread", repo, coverage)
		}
	}
}

// rulesSourceRow writes repo's row as the reconcile's rules half and the evaluator's writer half
// would, for the source's rows below.
func rulesSourceRow(t *testing.T, ctx context.Context, r *WindowReconcile, repo string, row rulesRow) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_rules_observations (repo, trunk, known, unread, required_check, integration_id, observed_at,
			writer_app_id, writer_revision, writer_seen_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		repo, row.trunk, row.known, row.unread, row.required, row.integration, row.observedAt, row.writerApp, row.writerRevision, row.writerSeenAt); err != nil {
		t.Fatalf("write the observation of %s: %v", repo, err)
	}
}

// errFailingQueryer is a database read that fails.
var errFailingQueryer = errors.New("the database read failed")

type refusedRulesQueryer struct{}

func (refusedRulesQueryer) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{} }
func (refusedRulesQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errFailingQueryer
}

type failingRow struct{}

func (failingRow) Scan(...any) error { return errFailingQueryer }

// The source answers the row as mergewindow.RulesObservation and the trunk as refs/heads/ and the
// default branch the window last read: a writer half older than mergewindow.CoverageFresh reads
// as no build (no_writer), a row with no writer half as no App (wrong_app), and a read that fails
// is an error, which every consumer judges unread.
func TestRulesObservationSourceAnswersTheRow(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	fresh, stale := now.Add(-time.Minute), now.Add(-mergewindow.CoverageFresh-time.Second)
	const revision = "0123456789abcdef0123456789abcdef01234567"
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', $1), ('acme/stale', 'trunk', 'base', '{}', $1), ('acme/nowriter', 'main', 'base', '{}', $1)`, now); err != nil {
		t.Fatal(err)
	}
	rulesSourceRow(t, ctx, r, "acme/widgets", rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: 42, observedAt: &fresh,
		writerApp: 42, writerRevision: revision, writerSeenAt: &fresh})
	rulesSourceRow(t, ctx, r, "acme/stale", rulesRow{trunk: "refs/heads/trunk", known: true, required: true, integration: 42, observedAt: &fresh,
		writerApp: 42, writerRevision: revision, writerSeenAt: &stale})
	rulesSourceRow(t, ctx, r, "acme/nowriter", rulesRow{trunk: "refs/heads/main", known: true, required: true, integration: 42, observedAt: &fresh})
	source := NewWindowRulesSource(r.pool, func() time.Time { return now })
	for _, row := range []struct {
		repo     string
		trunk    string
		coverage mergewindow.Coverage
	}{
		{repo: "acme/widgets", trunk: "refs/heads/main", coverage: mergewindow.Coverage{Enforced: true}},
		{repo: "acme/stale", trunk: "refs/heads/trunk", coverage: mergewindow.Coverage{Reason: mergewindow.CoverageNoWriter}},
		{repo: "acme/nowriter", trunk: "refs/heads/main", coverage: mergewindow.Coverage{Reason: mergewindow.CoverageWrongApp}},
		{repo: "acme/unnamed", coverage: mergewindow.Coverage{Reason: mergewindow.CoverageUnread}},
	} {
		trunk, err := source.Trunk(ctx, row.repo)
		if err != nil || trunk != row.trunk {
			t.Fatalf("the trunk of %s is %q, %v; want %q", row.repo, trunk, err, row.trunk)
		}
		if coverage := mergewindow.CoverageAt(ctx, source, source, row.repo, now); coverage != row.coverage {
			t.Fatalf("the coverage of %s is %+v, want %+v", row.repo, coverage, row.coverage)
		}
	}
	observation, err := source.Rules(ctx, "acme/widgets")
	want := mergewindow.RulesObservation{Repo: "acme/widgets", Trunk: "refs/heads/main", Known: true, RequiredCheck: true, IntegrationID: 42,
		WriterAppID: 42, WriterRevision: revision, ObservedAt: fresh}
	if err != nil || !observation.ObservedAt.Equal(want.ObservedAt) {
		t.Fatalf("the observation of acme/widgets is %+v, %v; want %+v", observation, err, want)
	}
	observation.ObservedAt = want.ObservedAt
	if observation != want {
		t.Fatalf("the observation of acme/widgets is %+v, want %+v", observation, want)
	}
	failing := NewWindowRulesSource(refusedRulesQueryer{}, nil)
	if _, err := failing.Rules(ctx, "acme/widgets"); !errors.Is(err, errFailingQueryer) {
		t.Fatalf("a failed read of the observation answered %v, want its error", err)
	}
	if _, err := failing.Trunk(ctx, "acme/widgets"); !errors.Is(err, errFailingQueryer) {
		t.Fatalf("a failed read of the trunk answered %v, want its error", err)
	}
	if coverage := mergewindow.CoverageAt(ctx, failing, failing, "acme/widgets", now); coverage.Reason != mergewindow.CoverageUnread {
		t.Fatalf("the coverage a failed read gives is %+v, want unread", coverage)
	}
}
