package mergewindow_test

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// A run adopted while a create of a success holds its head is not confirmed, since that create can
// still land above it. Here R, P's failure from a session that lost its lease, has its receipt, and
// S2, P's success from the session after it, is journaled and holds P with no answer yet. P's
// verdict is a failure. The read R's receipt brings adopts R, GitHub's latest and highest so far;
// the pass posts P's failure again all the same, and once S2 lands, GitHub's latest at P by
// completed_at is still a failure. Negative control: adopting R confirmed posts nothing, and S2's
// success becomes GitHub's latest until its hold ends.
func TestARunAdoptedWhileASuccessMayLandIsNotConfirmed(t *testing.T) {
	x := newPair(t)
	h := x.h
	ctx := t.Context()
	// Every run before this pass's completes an hour back, R and S2 a second and two after the
	// first: the pass's own runs complete after them all.
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	stamped := func(at time.Time) *githubapp.Client {
		return h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: completedAtTransport{at}}))
	}
	h.Evaluator = replica(h.Evaluator)
	h.Evaluator.GitHub = stamped(base)
	h.Approve(2, x.q)
	h.Pass()
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	h.Evaluator = replica(h.Evaluator)
	h.Evaluator.GitHub = h.GitHubClient()
	now := h.Clock.Now()
	var rid, sid int64
	if err := h.Store.Pool.QueryRow(ctx, `insert into check_run_post_attempts (installation,attempted_at,repo,head_sha,check_name,unresolved,creates_run)
		values ('installation:1',$1,$2,$3,'merge-window',true,true) returning id`, now.Add(-10*time.Second), mergewindowtest.Repo, x.p).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	r := stamped(base.Add(time.Second))
	token, _, err := r.RepositoryChecksToken(ctx, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.CreateCheckRun(ctx, token, "o", "r", githubapp.CheckRunPost{Name: checknames.MergeWindowCheck, HeadSHA: x.p, Conclusion: "failure",
		Title: "Held by #2", Summary: "R", ExternalID: x.p + ":" + strconv.FormatInt(rid, 10)})
	if err != nil {
		t.Fatal(err)
	}
	// R's receipt, as publicationReceipt records it, then S2's journal, as beginPublication writes it.
	publicationSQL(t, h, fmt.Sprintf(`update check_run_post_attempts set received_run_id=%d, observe_after=null
		where id = any((select check_run_attempts_in_turn(array[%d]))::bigint[])`, run, rid))
	if err := h.Store.Pool.QueryRow(ctx, `insert into check_run_post_attempts (installation,attempted_at,repo,head_sha,check_name,unresolved,creates_run,success_held_until,observe_after)
		values ('installation:1',$1,$2,$3,'merge-window',true,true,$4,$4) returning id`, now.Add(-5*time.Second), mergewindowtest.Repo, x.p, now.Add(70*time.Second)).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	publicationSQL(t, h, fmt.Sprintf(`update check_run_verdicts set confirmed=false where head_sha='%s'`, x.p))
	h.Settle(2, x.q)
	posted := len(h.Posted())

	h.Pass()

	failures := 0
	for _, p := range h.Posted()[posted:] {
		if p.Method == http.MethodPost && p.Head == x.p && p.Conclusion == "failure" {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("the pass that adopted R made %d failures at P, want one", failures)
	}
	s2 := stamped(base.Add(2 * time.Second))
	token, _, err = s2.RepositoryChecksToken(ctx, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.CreateCheckRun(ctx, token, "o", "r", githubapp.CheckRunPost{Name: checknames.MergeWindowCheck, HeadSHA: x.p, Conclusion: "success",
		Title: freeTitle(1), Summary: "S2", ExternalID: x.p + ":" + strconv.FormatInt(sid, 10)}); err != nil {
		t.Fatal(err)
	}
	var latest mergewindowtest.PostedCheckRun
	for _, p := range h.Posted() {
		if p.Method == http.MethodPost && p.Head == x.p && (latest.ID == 0 || p.CompletedAt.After(latest.CompletedAt) ||
			p.CompletedAt.Equal(latest.CompletedAt) && p.ID > latest.ID) {
			latest = p
		}
	}
	if latest.Conclusion != "failure" {
		t.Fatalf("GitHub's latest at P once S2 landed is %d %s, want P's failure", latest.ID, latest.Conclusion)
	}
}
