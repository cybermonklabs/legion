package delivery

import (
	"cmp"
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	refreshCutNumber = 6
	refreshCutHead   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	refreshCutMerge  = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
)

func seedRefreshRow(t *testing.T, r *cutRig, ctx context.Context, url, readVia string) {
	t.Helper()
	issue := r.issue
	learned := time.Now().Add(-2 * time.Hour)
	head := PullRequestHead{
		Repo: forkRepo, Number: refreshCutNumber, HeadSHA: refreshCutHead, HeadRef: "legion/work", BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, Title: r.issue + " the work",
		URL: url, EventAt: &learned, CheckedAt: &learned, ReadVia: readVia,
	}
	if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
		t.Fatalf("store the legacy merged row of %s#%d: %v", forkRepo, refreshCutNumber, err)
	}
	if _, err := r.pool.Exec(ctx, `
		update pull_request_heads set merged_at = null, event_at = null, attribution_rule = 0
		where repo = $1 and number = $2`, forkRepo, refreshCutNumber); err != nil {
		t.Fatalf("make %s#%d a legacy merged row with no time of merge: %v", forkRepo, refreshCutNumber, err)
	}
}

func refreshCutGitHub(t *testing.T, r *cutRig, detailRepo string) {
	t.Helper()
	r.fake.handle("GET /repos/"+detailRepo+"/pulls/6", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": refreshCutNumber, "title": "Tidy the build", "body": "",
			"html_url": "https://github.com/" + detailRepo + "/pull/6", "state": "closed", "merged": true,
			"merged_at": "2026-12-01T10:00:00Z", "merge_commit_sha": refreshCutMerge, "updated_at": "2026-12-01T10:00:00Z",
			"head": map[string]any{"ref": "legion/work", "sha": refreshCutHead, "repo": map[string]any{"full_name": forkRepo}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": detailRepo}},
		})
	})
	r.fake.handle("GET /repos/"+detailRepo+"/pulls/6/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, cutRigCommits([2]string{refreshCutHead, r.other + ": the work"}))
	})
}

type refreshCut struct {
	name          string
	kind          CallKind
	tokenLifetime time.Duration
	waits         bool
	url           string
	readVia       string
	detailRepo    string
	scenario      func(t *testing.T, r *cutRig)
	cut           func(t *testing.T, r *cutRig) <-chan struct{}
	slotted       bool
}

// TestAMergeTimeRefreshTheDeadlineCutMakesNoWriteAndAnswersTheCut is the merge-time refresh's
// column of the cut matrix, the writer's refresh (RefreshPullRequestHead) and the read-only one
// (ReadPullRequestHead) alike: a cut of each call the refresh makes leaves the pull request's
// row exactly as it was (no upsert, no stamp, no leaveUnreadIfOvertaken), answers no row to a
// read-only caller, and answers the call it cut with the pull request as its error, and the next
// healthy refresh writes what a refresh nothing cut writes.
func TestAMergeTimeRefreshTheDeadlineCutMakesNoWriteAndAnswersTheCut(t *testing.T) {
	t.Parallel()
	const (
		detail  = "GET /repos/acme/widgets/pulls/6"
		commits = "GET /repos/acme/widgets/pulls/6/commits"
		token   = "POST /app/installations/1/access_tokens"
	)
	moved := "https://github.com/" + parentRepo + "/pull/6"
	for _, row := range []refreshCut{
		{name: "C1 the call-slot wait of the pull request's detail", kind: CallSlotWait, tokenLifetime: time.Hour, slotted: true},
		{
			name: "C9 the wait to try the detail again after a 502", kind: CallPullDetail, tokenLifetime: time.Hour, waits: true,
			scenario: func(t *testing.T, r *cutRig) { r.answerStatusOnce(detail, http.StatusBadGateway) },
		},
		{
			name: "C10 a 504 of the commit pages the deadline keeps from being tried again", kind: CallCommitPages, tokenLifetime: time.Hour, waits: true,
			scenario: func(t *testing.T, r *cutRig) { r.answerStatusOnce(commits, http.StatusGatewayTimeout) },
		},
		{name: "C12 the refresh's token mint", kind: CallRefreshMint, tokenLifetime: time.Minute, cut: heldFirst(token)},
		{
			name: "C13 the own-repository read of a moved pull request", kind: CallOwnRepository, tokenLifetime: time.Hour, url: moved,
			detailRepo: parentRepo, cut: heldFirst("GET /repos/" + parentRepo + "/pulls/6"),
		},
		{name: "C14 the pull request's detail", kind: CallPullDetail, tokenLifetime: time.Hour, cut: heldFirst(detail)},
		{name: "C15 the pull request's commit pages (N2, X8)", kind: CallCommitPages, tokenLifetime: time.Hour, cut: heldFirst(commits)},
		{
			name: "X9 the commit pages of a row read through a fork", kind: CallCommitPages, tokenLifetime: time.Hour, readVia: "acme/fork",
			detailRepo: "acme/widgets", cut: heldFirst(commits),
		},
		{name: "C16 the installation lookup inside the refresh's mint", kind: CallInstallationLookup, tokenLifetime: time.Minute, cut: heldFirst("GET /repos/acme/widgets/installation")},
		{
			name: "C17 the installation grant read inside the refresh's mint", kind: CallGrantRead, tokenLifetime: time.Minute,
			scenario: func(t *testing.T, r *cutRig) { r.primeGrantRead(t) },
			cut:      heldFirst("GET /app/installations/1"),
		},
	} {
		for _, writer := range []bool{true, false} {
			name := row.name + ", the read-only refresh"
			if writer {
				name = row.name + ", the writer's refresh"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runRefreshCut(t, row, writer)
			})
		}
	}
}

func runRefreshCut(t *testing.T, row refreshCut, writer bool) {
	t.Helper()
	r := newCutRig(t, row.tokenLifetime)
	url := row.url
	if url == "" {
		url = "https://github.com/acme/widgets/pull/6"
	}
	detailRepo := cmp.Or(row.detailRepo, forkRepo)
	refreshCutGitHub(t, r, detailRepo)
	if detailRepo != forkRepo {
		refreshCutGitHub(t, r, forkRepo)
	}
	seedRefreshRow(t, r, r.ctx, url, row.readVia)
	if row.scenario != nil {
		row.scenario(t, r)
	}
	if row.slotted {
		if _, err := r.client.RepositoryToken(r.ctx, "acme", "widgets"); err != nil {
			t.Fatalf("cache the token the refresh mints: %v", err)
		}
	}
	before := headRowWhole(t, r.ctx, r.pool, forkRepo, refreshCutNumber)
	waits := newStoppedWaits()
	attributor := NewAttributor()
	if row.waits {
		attributor = attributor.WithPageWaits(waits)
	}
	ctx := r.deadline()
	var arrived <-chan struct{} = waits.waiting
	switch {
	case row.slotted:
		pool := make(chan struct{}, 1)
		pool <- struct{}{}
		ctx = WithCallSlots(ctx, pool, 1)
		limit := ctx.Value(callSlotsKey{}).(callSlots).limit
		waiting := make(chan struct{})
		arrived = waiting
		go func() {
			testwait.Eventually(t, "the refresh's detail to wait for a slot of the full pool", func() bool { return len(limit) == 1 })
			close(waiting)
		}()
	case row.cut != nil:
		arrived = row.cut(t, r)
	}
	type answer struct {
		heads int
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		if writer {
			done <- answer{err: attributor.RefreshPullRequestHead(ctx, r.pool, r.client, nil, nil, forkRepo, refreshCutNumber, time.Now())}
			return
		}
		pulls, err := attributor.ReadPullRequestHead(ctx, r.pool, r.client, nil, forkRepo, refreshCutNumber, time.Now(), HeadAnswers{})
		done <- answer{heads: len(pulls.Heads), err: err}
	}()
	testwait.Receive(t, "the refresh's held call to reach GitHub", arrived)
	r.cut(errCutRigDeadline)
	cut := testwait.Receive(t, "the refresh the deadline cut to return", done)
	wantCutNamed(t, cut.err, row.kind, "acme/widgets#6")
	if cut.heads != 0 {
		t.Errorf("the read-only refresh the deadline cut answered %d rows to lay on its request, want none", cut.heads)
	}
	if after := headRowWhole(t, r.ctx, r.pool, forkRepo, refreshCutNumber); after != before {
		t.Errorf("the refresh the deadline cut changed the row of %s#6 from\n%s\nto\n%s\nwant it as it was", forkRepo, before, after)
	}
	r.holds(nil)
	r.answers(nil)
	if !writer {
		return
	}
	if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, nil, nil, forkRepo, refreshCutNumber, time.Now()); err != nil {
		t.Fatalf("the healthy refresh after the cut: %v", err)
	}
	oracle, oracleCtx := deliveryTestPool(t)
	seedHeadIssue(t, oracleCtx, oracle, 1)
	seedHeadIssue(t, oracleCtx, oracle, 2)
	oracleRig := &cutRig{t: t, ctx: oracleCtx, pool: oracle, issue: r.issue, other: r.other}
	seedRefreshRow(t, oracleRig, oracleCtx, url, row.readVia)
	if err := NewAttributor().RefreshPullRequestHead(oracleCtx, oracle, r.client, nil, nil, forkRepo, refreshCutNumber, time.Now()); err != nil {
		t.Fatalf("the refresh of the same GitHub that nothing cut: %v", err)
	}
	if got, want := storedHeadRows(t, r.ctx, r.pool), storedHeadRows(t, oracleCtx, oracle); got != want {
		t.Errorf("the healthy refresh after the cut left\n%s\nwant what a refresh nothing cut leaves:\n%s", got, want)
	}
}

// TestAMergeTimeRefreshTakesTheCutItsDiscoveryLeftInTheMemo is row X5: the request's discovery
// reads a pull request's commits, the request's merge-time refresh of the same pull request waits
// on that read in the memo, and the deadline cuts it. The refresh takes the cut as its own
// (a memo hit is entered with the outcome of the read it reuses), writes nothing and answers the
// cut, rather than storing the row with an error the attribution swallowed.
func TestAMergeTimeRefreshTakesTheCutItsDiscoveryLeftInTheMemo(t *testing.T) {
	t.Parallel()
	r := newCutRig(t, time.Hour)
	refreshCutGitHub(t, r, forkRepo)
	seedRefreshRow(t, r, r.ctx, "https://github.com/acme/widgets/pull/6", "")
	r.fake.handle("GET /repos/acme/widgets/commits/"+refreshCutHead+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		pull := cutRigPull(refreshCutNumber, refreshCutHead, "Tidy the build", "closed")
		pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, "2026-12-01T10:00:00Z", refreshCutMerge
		mustEncode(t, w, []any{pull})
	})
	r.holds(holdFirst("GET /repos/acme/widgets/pulls/6/commits"))
	messages := &CommitMessageReads{}
	attributor := NewAttributor()
	discovered := make(chan error, 1)
	go func() {
		_, err := attributor.ReadCommitPulls(r.deadline(), r.pool, r.client, messages, forkRepo, refreshCutHead, time.Now())
		discovered <- err
	}()
	testwait.Receive(t, "the discovery's read of pull request 6's commits to reach GitHub", r.arrived)
	before := headRowWhole(t, r.ctx, r.pool, forkRepo, refreshCutNumber)
	tracer := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(tracer.release) })
	t.Cleanup(release)
	traced := storetest.Traced(t, r.pool, tracer, nil)
	refreshed := make(chan error, 1)
	go func() {
		refreshed <- attributor.RefreshPullRequestHead(r.deadline(), traced, r.client, nil, messages, forkRepo, refreshCutNumber, time.Now())
	}()
	testwait.Receive(t, "the refresh to attribute pull request 6 after its detail answered", tracer.paused)
	r.cut(errCutRigDeadline)
	testwait.Receive(t, "the discovery the deadline cut to return", discovered)
	release()
	err := testwait.Receive(t, "the refresh that waited on the discovery's read in the memo to return", refreshed)
	wantCutNamed(t, err, CallMemoHit, "acme/widgets#6")
	if after := headRowWhole(t, r.ctx, r.pool, forkRepo, refreshCutNumber); after != before {
		t.Errorf("the refresh that took the discovery's cut from the memo changed the row from\n%s\nto\n%s\nwant it as it was", before, after)
	}
}
