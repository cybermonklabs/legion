package prclose

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestCloseAttemptAnswers covers the cells in records.go that need a particular stored state.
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
			t.Parallel()
			r := newRulesRig(t)
			key := r.seedClose(1, "done", r.now)
			r.exec(`insert into pull_request_closes (repo, number, issue_key, rule, status, entry_event, entered_at,
				comment_id, commented_at, refused_at, close_sent_at)
				select $1, 1, $2, 'done', 'done', id, created_at,
					case when $3 then 901 end, case when $3 then created_at end, case when $4 then now() end,
					case when $5 then now() end
				from events where issue_key = $2 and type = 'issue.closed'`, testRepo, key, tc.state != unknown, tc.state == refused, tc.answer == reopened)
			switch tc.answer {
			case person:
				r.github.personEvent(1, "closed", r.now.Add(time.Second))
			case reopened:
				r.github.mu.Lock()
				r.github.appCloseEvent(1, r.now.Add(time.Second))
				r.github.mu.Unlock()
				r.github.personEvent(1, "reopened", r.now.Add(2*time.Second))
			case merged:
				r.github.amendPull(1, func(p *rulesPull) { p.state = "merged" })
			case locked:
				r.github.amendPull(1, func(p *rulesPull) { p.locked = true })
			case commitsOff:
				// The title alone credits the pull request to its issue, so the fresh read reads the
				// commits, and a 404 there is GitHub's lasting answer.
				r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = http.StatusNotFound })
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
			r.assertPullMethods(1, tc.methods...)
			if tc.state == commented && (tc.answer == person || tc.answer == reopened) {
				r.assertIssueEventPages(1, "1")
			} else {
				r.assertIssueEventPages(1)
			}
			r.assertGitHubState(1, tc.wantGitHub)
			r.assertCloseCounts(1, key, 1, tc.comments, tc.closes)
			var dropped, deferred, sent bool
			must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null, refused_at is not null, close_sent_at is not null
				from pull_request_closes where number = 1`).Scan(&dropped, &deferred, &sent))
			if dropped != tc.wantDropped || deferred != tc.wantRefused || sent != tc.wantSent {
				t.Errorf("dropped, refused, sent = %v, %v, %v; want %v, %v, %v", dropped, deferred, sent, tc.wantDropped, tc.wantRefused, tc.wantSent)
			}
			if tc.state == unknown {
				wantPosts := 0
				if tc.answer == applied {
					wantPosts = 1
				}
				r.github.mu.Lock()
				posted := len(r.github.comments[1])
				r.github.mu.Unlock()
				if posted != wantPosts {
					t.Errorf("comments stored on GitHub = %d, want %d", posted, wantPosts)
				}
			}
		})
	}
}

// A close's record waits for its issue's owner lock before its transaction begins
// (recordClose). The fake pauses the pass in the PATCH that closes the pull request, after every
// earlier step of the pass, and the test then takes the issue's owner lock from another
// connection and holds it past several session-level tries (storetest.HoldPastTries): the
// record's wait is the one backend queued behind it, and every sample of that backend must show
// the hold's own statement and no transaction older than one try. A record that begins first and
// takes the lock inside its transaction holds no transaction id for the wait either, so only the
// transaction's age tells the two apart. Once the lock is let go, the pass records the close and
// its event once.
func TestACloseRecordWaitsForItsIssuesOwnerLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	r := newRulesRig(t)
	key := r.seedClose(1, "done", r.now)
	closing, releaseClose := r.pauseClose()
	defer releaseClose()
	passed := r.startClosePass(t, closing)
	held := storetest.HeldOwner(store.IssueOwner(key), store.OwnerHoldStatement)
	err, samples := storetest.HoldPastTries(t, &store.Store{Pool: r.pool}, 0, held, func() error {
		releaseClose()
		return <-passed
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if err != nil {
		t.Fatalf("the close pass once the lock was released: %v", err)
	}
	r.assertGitHubState(1, "closed")
	r.assertCloseCounts(1, key, 1, 1, 1)
}

// pauseClose has the fake hold each PATCH that closes a pull request until release runs, telling
// closing as the PATCH arrives. release lets it go, once, however often it is called.
func (r *rulesRig) pauseClose() (closing <-chan struct{}, release func()) {
	arrived, let := make(chan struct{}, 1), make(chan struct{})
	var released sync.Once
	release = func() { released.Do(func() { close(let) }) }
	r.github.mu.Lock()
	r.github.beforeClose = func() {
		arrived <- struct{}{}
		<-let
	}
	r.github.mu.Unlock()
	return arrived, release
}

// startClosePass runs a close pass on a goroutine of its own, whose answer comes on passed, and
// waits for its PATCH closing the pull request to arrive on closing (pauseClose).
func (r *rulesRig) startClosePass(t *testing.T, closing <-chan struct{}) (passed <-chan error) {
	t.Helper()
	answered := make(chan error, 1)
	go func() { answered <- r.closePass() }()
	testwait.Receive(t, "the pass to send the pull request's close", closing)
	return answered
}
