package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errCutRigDeadline = errors.New("the cut rig's GitHub deadline passed")

const (
	cutRigCommit     = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	cutRigPastCommit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
)

type cutRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	issue   string
	other   string
	fake    *fakeGitHub
	client  *githubapp.Client
	stop    context.Context
	cut     context.CancelCauseFunc
	arrived chan struct{}
	reached sync.Once

	mu     sync.Mutex
	hold   func(r *http.Request) bool
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newCutRig(t *testing.T, tokenLifetime time.Duration) *cutRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	r := &cutRig{t: t, ctx: ctx, pool: pool, fake: newFakeGitHub(t), arrived: make(chan struct{})}
	r.issue, r.other = seedHeadIssue(t, ctx, pool, 1), seedHeadIssue(t, ctx, pool, 2)
	r.fake.tokenLifetime = tokenLifetime
	r.stop, r.cut = context.WithCancelCause(context.Background())
	t.Cleanup(func() { r.cut(nil) })
	r.client = newAppClient(t, githubtest.Spec{Handle: r.serve})
	return r
}

func (r *cutRig) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	hold, answer := r.hold, r.answer
	r.mu.Unlock()
	if hold != nil && hold(req) {
		r.reached.Do(func() { close(r.arrived) })
		select {
		case <-req.Context().Done():
		case <-r.t.Context().Done():
		}
		return
	}
	if answer != nil && answer(w, req) {
		return
	}
	r.fake.mux.ServeHTTP(w, req)
}

func (r *cutRig) holds(hold func(req *http.Request) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold = hold
}

func (r *cutRig) answers(answer func(w http.ResponseWriter, req *http.Request) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func askedFor(req *http.Request) string {
	return req.Method + " " + req.URL.Path
}

func holdFirst(asked string) func(req *http.Request) bool {
	return holdNth(asked, 1)
}

func holdNth(asked string, n int) func(req *http.Request) bool {
	var mu sync.Mutex
	seen := 0
	return func(req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if askedFor(req) != asked {
			return false
		}
		seen++
		return seen == n
	}
}

func holdFirstAfter(seen, asked string) func(req *http.Request) bool {
	var mu sync.Mutex
	after, held := false, false
	return func(req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case askedFor(req) == seen:
			after = true
		case after && !held && askedFor(req) == asked:
			held = true
			return true
		}
		return false
	}
}

func (r *cutRig) deadline() context.Context {
	return WithGitHubDeadline(r.ctx, r.stop)
}

func cutWhenHeld[Answer any](t *testing.T, r *cutRig, arrived <-chan struct{}, read func(ctx context.Context) Answer) Answer {
	t.Helper()
	done := make(chan Answer, 1)
	go func() { done <- read(r.deadline()) }()
	testwait.Receive(t, "the read's held call to reach GitHub", arrived)
	r.cut(errCutRigDeadline)
	return testwait.Receive(t, "the read the deadline cut to return", done)
}

type stoppedWaits struct {
	waiting chan struct{}
	once    sync.Once
}

func newStoppedWaits() *stoppedWaits {
	return &stoppedWaits{waiting: make(chan struct{})}
}

func (w *stoppedWaits) Sleep(ctx context.Context, _ time.Duration) error {
	w.once.Do(func() { close(w.waiting) })
	<-ctx.Done()
	return ctx.Err()
}

func (r *cutRig) answerStatusOnce(asked string, status int) {
	var once sync.Once
	r.answers(func(w http.ResponseWriter, req *http.Request) bool {
		answered := false
		if askedFor(req) == asked {
			once.Do(func() {
				answered = true
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			})
		}
		return answered
	})
}

func (r *cutRig) primeGrantRead(t *testing.T) {
	t.Helper()
	if _, err := r.client.RepositoryToken(r.ctx, "acme", "widgets"); err != nil {
		t.Fatalf("mint the token of acme/widgets that caches its installation: %v", err)
	}
	failed := false
	var once sync.Once
	r.answers(func(w http.ResponseWriter, req *http.Request) bool {
		if askedFor(req) != "POST /app/installations/1/access_tokens" {
			return false
		}
		once.Do(func() {
			failed = true
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
		})
		return failed
	})
	if _, err := r.client.RepositoryToken(r.ctx, "acme", "other"); err == nil {
		t.Fatal("the mint of acme/other's token answered a token, want the failure that drops the installation's grant")
	}
	r.answers(nil)
	r.fake.handle("GET /app/installations/{id}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 1, "app_slug": "delivery-test", "permissions": r.fake.permissions})
	})
}

func (r *cutRig) holdAnswered(t *testing.T, repo, sha string) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
		on conflict (repo, sha) do update set not_before = excluded.not_before, answered = true
	`, repo, sha, time.Now().Add(CommitPullHeldMost)); err != nil {
		t.Fatalf("hold %s at %s answered: %v", repo, sha, err)
	}
}

func heldAnswered(t *testing.T, ctx context.Context, pool *store.Pool, repo, sha string) bool {
	t.Helper()
	var held bool
	if err := pool.QueryRow(ctx, `select exists (select from commit_pull_reads where lower(repo) = lower($1) and sha = $2)`,
		repo, sha).Scan(&held); err != nil {
		t.Fatalf("read the holds of %s at %s: %v", repo, sha, err)
	}
	return held
}

func storedHeadRows(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select repo || '#' || number || ' at ' || head_sha || ' ' || state || ' issue ' || coalesce(issue_key, '-') ||
			' complete ' || attribution_complete || ' via ' || coalesce(read_via, '-') ||
			' merged ' || coalesce(to_char(merged_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'), '-') ||
			' merge ' || merge_commit_sha
		from pull_request_heads order by repo, number`)
	if err != nil {
		t.Fatalf("read the stored head rows: %v", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a stored head row: %v", err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored head rows: %v", err)
	}
	return strings.Join(held, "\n")
}

func headRowWhole(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) string {
	t.Helper()
	var row string
	if err := pool.QueryRow(ctx, `select coalesce((select row_to_json(h)::text from pull_request_heads h where repo = $1 and number = $2), 'no row')`,
		repo, number).Scan(&row); err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return row
}

func wantCutNamed(t *testing.T, err error, kind CallKind, pull string) {
	t.Helper()
	want := "the GitHub deadline cut the " + string(kind)
	if pull != "" {
		want += " of " + pull
	}
	if err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, errCutRigDeadline) {
		t.Errorf("the read the deadline cut answered %v, want an error that names %q and the deadline", err, want)
	}
}

func cutRigPull(number int, head, title, state string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state":    state, "merged": false, "updated_at": "2026-12-10T05:13:17Z",
		"head": map[string]any{"ref": "legion/x", "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}},
	}
}

func cutRigCommits(messages ...[2]string) []map[string]any {
	commits := make([]map[string]any, 0, len(messages))
	for _, held := range messages {
		commits = append(commits, map[string]any{"sha": held[0], "commit": map[string]any{"message": held[1]}})
	}
	return commits
}
