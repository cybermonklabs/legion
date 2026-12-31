package prclose

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCloseAttemptAnswers(t *testing.T) {
	t.Parallel()
	const (
		unknown   = "comment unknown"
		commented = "commented"
		refused   = "refused"

		ok         = "200"
		denied     = "4xx"
		applied    = "5xx applied"
		notApplied = "5xx not applied"
		person     = "closed by a person"
		merged     = "merged"
		locked     = "locked or archived"
		noGrant    = "grant missing"
		reopened   = "App close, then reopen"
		commitsOff = "commits refused"
	)
	get, post, patch := http.MethodGet, http.MethodPost, http.MethodPatch
	open := serialDoneCases(t)
	for _, tc := range []struct {
		state, answer                      string
		methods                            []string
		wantGitHub                         string
		comments, closes                   int
		wantDropped, wantRefused, wantSent bool
	}{
		{unknown, denied, []string{get, get, post}, "open", 0, 0, false, true, false},
		{unknown, applied, []string{get, get, post}, "open", 0, 0, false, true, false},
		{unknown, notApplied, []string{get, get, post}, "open", 0, 0, false, true, false},
		{unknown, person, []string{get, get}, "closed", 0, 0, true, false, false},
		{unknown, merged, []string{get, get}, "merged", 0, 0, true, false, false},
		{unknown, noGrant, []string{get, get}, "open", 0, 0, false, false, false},
		{commented, ok, []string{get, patch}, "closed", 1, 1, false, false, true},
		{commented, person, []string{get}, "closed", 1, 0, true, false, false},
		{commented, merged, []string{get}, "merged", 1, 0, true, false, false},
		{commented, locked, []string{get}, "open", 1, 0, false, true, false},
		{commented, noGrant, []string{get}, "open", 1, 0, false, false, false},
		{commented, reopened, []string{get}, "open", 1, 1, false, false, true},
		{commented, commitsOff, []string{get}, "open", 1, 0, false, true, false},
		{refused, denied, []string{get, patch}, "open", 1, 0, false, true, false},
		{refused, applied, []string{get, patch}, "closed", 1, 0, false, true, true},
		{refused, notApplied, []string{get, patch}, "open", 1, 0, false, true, true},
		{refused, merged, []string{get}, "merged", 1, 0, true, true, false},
		{refused, locked, []string{get}, "open", 1, 0, false, true, false},
	} {
		t.Run(tc.state+" / "+tc.answer, func(t *testing.T) {
			r, pr, key := open(t)
			r.exec(`insert into pull_request_closes (repo, number, issue_key, rule, status, entry_event, entered_at,
				comment_id, commented_at, refused_at, close_sent_at)
				select $1, $2, $3, 'done', 'done', id, created_at,
					case when $4 then 901 end, case when $4 then created_at end, case when $5 then now() end,
					case when $6 then now() end
				from events where issue_key = $3 and type = 'issue.closed'`, testRepo, pr, key, tc.state != unknown, tc.state == refused, tc.answer == reopened)
			switch tc.answer {
			case person:
				r.github.personEvent(pr, "closed", r.now.Add(time.Second))
			case reopened:
				r.github.mu.Lock()
				r.github.appCloseEvent(pr, r.now.Add(time.Second))
				r.github.mu.Unlock()
				r.github.personEvent(pr, "reopened", r.now.Add(2*time.Second))
			case merged:
				r.github.amendPull(pr, func(p *rulesPull) { p.state = "merged" })
			case locked:
				r.github.amendPull(pr, func(p *rulesPull) { p.locked = true })
			case commitsOff:
				r.github.amendPull(pr, func(p *rulesPull) { p.commitStatus = http.StatusNotFound })
			}
			r.github.mu.Lock()
			switch tc.answer {
			case denied, notApplied:
				status := http.StatusForbidden
				if tc.answer == notApplied {
					status = http.StatusInternalServerError
				}
				if tc.state == unknown {
					r.github.commentRefusal = status
				} else {
					r.github.patchRefusal = status
				}
			case applied:
				if tc.state == unknown {
					r.github.loseCommentAnswer = true
				} else {
					r.github.loseCloseAnswer = true
				}
			case noGrant:
				r.github.noWriteGrant = true
			}
			r.github.mu.Unlock()

			r.pass()
			r.assertPullMethods(pr, tc.methods...)
			if tc.state == commented && (tc.answer == person || tc.answer == reopened) {
				r.assertIssueEventPages(pr, "1")
			} else {
				r.assertIssueEventPages(pr)
			}
			r.assertGitHubState(pr, tc.wantGitHub)
			r.assertCloseCounts(pr, key, 1, tc.comments, tc.closes)
			var dropped, deferred, sent bool
			must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null, refused_at is not null, close_sent_at is not null
				from pull_request_closes where repo = $1 and number = $2`, testRepo, pr).Scan(&dropped, &deferred, &sent))
			if dropped != tc.wantDropped || deferred != tc.wantRefused || sent != tc.wantSent {
				t.Errorf("dropped, refused, sent = %v, %v, %v; want %v, %v, %v", dropped, deferred, sent, tc.wantDropped, tc.wantRefused, tc.wantSent)
			}
			if tc.state == unknown {
				wantPosts := 0
				if tc.answer == applied {
					wantPosts = 1
				}
				r.github.mu.Lock()
				posted := len(r.github.comments[pr])
				r.github.mu.Unlock()
				if posted != wantPosts {
					t.Errorf("comments stored on GitHub = %d, want %d", posted, wantPosts)
				}
			}
		})
	}
}

type watchedLimits struct {
	githubapp.Limits
	read func()
}

func (l watchedLimits) Held(ctx context.Context, scope string) ([]limitstate.Limit, error) {
	l.read()
	return l.Limits.Held(ctx, scope)
}

func TestACloseWhoseLeaseMovedOnWritesAndSendsNothingMore(t *testing.T) {
	t.Parallel()
	const (
		none      = "no attempt"
		attempted = "attempted"
		commented = "commented"
		sent      = "close sent"

		mint      = "the close token"
		limitRead = "the rate limit read before the write"
	)
	comments, events := commentsPath(1), "/repos/"+testRepo+"/issues/1/events"
	for _, tc := range []struct {
		name, state   string
		arrange       func(r *rulesRig)
		method, stall string
		writes        []string
	}{
		{"insert the attempt", none, nil, http.MethodPost, mint, nil},
		{"post the comment", attempted, nil, http.MethodPost, mint, nil},
		{"send the close", commented, nil, http.MethodPost, mint, nil},
		{"post the comment once its rate limit is read", attempted, nil, http.MethodPost, limitRead, nil},
		{"send the close once its rate limit is read", commented, nil, http.MethodPatch, limitRead, nil},
		{"record the comment", attempted, nil, http.MethodPost, comments, []string{http.MethodPost}},
		{"record a refused comment", attempted, func(r *rulesRig) { r.github.commentRefusal = http.StatusForbidden },
			http.MethodPost, comments, []string{http.MethodPost}},
		{"record the close", commented, nil, http.MethodPatch, pullPath(1), []string{http.MethodPatch}},
		{"abandon the attempt", attempted, func(r *rulesRig) {
			other := r.issue("ACME", 2, nil, nil)
			r.github.amendPull(1, func(pull *rulesPull) { pull.key = other })
		}, http.MethodGet, comments, nil},
		{"drop the attempt", commented, func(r *rulesRig) { r.github.personEvent(1, "closed", r.now) }, http.MethodGet, events, nil},
		{"clear the sent close", sent, nil, http.MethodGet, events, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.seedClose(1, "done", r.now.Add(-time.Minute))
			if tc.state != none {
				r.exec(`insert into pull_request_closes (repo, number, issue_key, rule, status, entry_event, entered_at, comment_id, commented_at, close_sent_at)
					select $1, 1, $2, 'done', 'done', id, created_at,
						case when $3 then 901 end, case when $3 then created_at end, case when $4 then now() end
					from events where issue_key = $2 and type = 'issue.closed'`, testRepo, key, tc.state != attempted, tc.state == sent)
			}
			if tc.arrange != nil {
				tc.arrange(r)
			}
			stored := func() (rows string) {
				if err := r.pool.QueryRow(r.ctx, `select format('attempts [%s], close events %s',
					(select string_agg(to_jsonb(c)::text, ', ') from pull_request_closes c),
					(select count(*) from events where type = $1))`, model.IssuePullRequestClosed.Type()).Scan(&rows); err != nil {
					t.Errorf("read the close's rows: %v", err)
				}
				return rows
			}
			const lease = "close-test"
			fence, err := duty.AdvanceGeneration(r.ctx, r.pool, lease)
			must(t, err)
			var minted atomic.Bool
			want := ""
			move := func() {
				if want != "" {
					return
				}
				if _, err := duty.AdvanceGeneration(r.ctx, r.pool, lease); err != nil {
					t.Errorf("advance the lease's generation: %v", err)
				}
				want = stored()
			}
			r.client = newRulesClient(t, r.github, githubapp.WithLimits(watchedLimits{ratelimit.New(r.pool), func() {
				if tc.stall == limitRead && minted.Load() {
					move()
				}
			}}))
			r.github.beforeRequest = func(method, path, body string) {
				if strings.HasSuffix(path, "/access_tokens") && strings.Contains(body, `"pull_requests":"write"`) {
					path = mint
					minted.Store(true)
				}
				if method == tc.method && path == tc.stall {
					move()
				}
			}
			former := *r
			var end func()
			former.ctx, end = duty.WithFence(r.ctx, fence)
			defer end()
			if err := former.closePass(); !errors.Is(err, duty.ErrFenced) {
				t.Errorf("the former holder's pass answered %v, want %v", err, duty.ErrFenced)
			}
			if want == "" {
				t.Fatalf("control: the pass never reached %s %s", tc.method, tc.stall)
			}
			if got := stored(); got != want {
				t.Errorf("the former holder left %s\nwant %s", got, want)
			}
			var writes []string
			for _, request := range r.github.requests() {
				if request.method == http.MethodPatch || request.method == http.MethodPost && request.path == comments {
					writes = append(writes, request.method)
				}
			}
			if !slices.Equal(writes, tc.writes) {
				t.Errorf("the pass sent the pull request's writes %v, want %v", writes, tc.writes)
			}
		})
	}
}

func TestACloseCommentThatWaitedNamesNoIssueWhoseProjectTurnedPrivate(t *testing.T) {
	t.Parallel()
	r := newRulesRig(t)
	key := r.seedReason("done", testRepo)
	var minted atomic.Bool
	turned := false
	turn := sync.OnceFunc(func() {
		tag, err := r.pool.Exec(r.ctx, `update projects set visibility = 'private', owner = 'alex' where key = 'ACME'`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("make the project private: %v, %v", tag, err)
		}
		turned = true
	})
	r.github.beforeRequest = func(_, path, body string) {
		if strings.HasSuffix(path, "/access_tokens") && strings.Contains(body, `"pull_requests":"write"`) {
			minted.Store(true)
		}
	}
	r.client = newRulesClient(t, r.github, githubapp.WithLimits(watchedLimits{ratelimit.New(r.pool), func() {
		if minted.Load() {
			turn()
		}
	}}))
	r.pass()
	if !turned {
		t.Fatal("control: the pass read no rate limit before the comment")
	}
	r.assertPull(1, key, false)
	r.pass()
	r.assertPull(1, key, true)
	r.assertCloseComment(1, unnamedComment)
}

type failedRead struct {
	sql  string
	at   int32
	seen atomic.Int32
}

func (f *failedRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, f.sql) || f.seen.Add(1) != f.at {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (*failedRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAReadThatFailsLeavesTheCloseCommentUnsent(t *testing.T) {
	t.Parallel()
	const project, repository = "p.visibility = 'private'", "from merge_window_repositories where repo = $1"
	for _, tc := range []struct {
		name, visibility, sql string
		at                    int32
		comment               string
	}{
		{"the project, before the comment is written", "public", project, 1, doneComment},
		{"the project, before the comment is sent", "public", project, 2, doneComment},
		{"the repository of a private project's issue", "private", repository, 1, unnamedComment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.seedReason("done", testRepo)
			r.exec(`update projects set visibility = $1, owner = 'alex' where key = 'ACME'`, tc.visibility)
			pool, fault := r.pool, &failedRead{sql: tc.sql, at: tc.at}
			r.pool = storetest.Traced(t, pool, fault, nil)
			if err := r.closePass(); err == nil || fault.seen.Load() != tc.at {
				t.Errorf("the pass whose read %d of these failed read %d and answered %v, want an error", tc.at, fault.seen.Load(), err)
			}
			r.assertPull(1, key, false)
			r.pool = pool
			r.pass()
			r.assertPull(1, key, true)
			r.assertCloseComment(1, tc.comment)
		})
	}
}
