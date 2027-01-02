//go:build testhooks

package mergewindow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const publisherCheck = "Dispatch verification"

type publisherFixture struct {
	*mergewindowtest.GitHub
	Store     *store.Store
	Clock     *clocktest.Fake
	t         *testing.T
	publisher *mergewindow.CheckPublisher
}

func newPublisher(t *testing.T) publisherFixture {
	t.Helper()
	db := storetest.Open(t)
	github, client := mergewindowtest.NewPublicationGitHub(t)
	c := clocktest.Held()
	return publisherFixture{GitHub: github, Store: db, Clock: c, t: t, publisher: &mergewindow.CheckPublisher{
		Pool: db.Pool, GitHub: client, CheckName: publisherCheck,
		Tables: mergewindow.CheckRunTables, Clock: c,
	}}
}

func (f publisherFixture) Exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.Store.Pool.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f publisherFixture) publish(posts ...mergewindow.HeadPost) mergewindow.PublishOutcome {
	f.t.Helper()
	out, err := f.tryPublish(posts...)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f publisherFixture) tryPublish(posts ...mergewindow.HeadPost) (mergewindow.PublishOutcome, error) {
	f.t.Helper()
	ctx := f.t.Context()
	lease, err := f.Store.Pool.Acquire(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer lease.Release()
	return f.publisher.Publish(ctx, lease, mergewindowtest.Repo, posts)
}

func (f publisherFixture) post(conclusion string) mergewindow.HeadPost {
	return mergewindow.HeadPost{Head: "1111111111111111111111111111111111111111", Conclusion: conclusion, Title: "Decision", Summary: "Evidence", Revision: 17,
		Current: func(context.Context, store.Queryer) (bool, error) { return true, nil }}
}

func (f publisherFixture) row(head string) (id, revision, app int64, conclusion string, confirmed bool) {
	f.t.Helper()
	if err := f.Store.Pool.QueryRow(f.t.Context(), `select check_run_id, decision_revision, app_id, conclusion, confirmed
		from check_run_verdicts where repo=$1 and head_sha=$2 and check_name=$3`, mergewindowtest.Repo, head, publisherCheck).
		Scan(&id, &revision, &app, &conclusion, &confirmed); err != nil {
		f.t.Fatal(err)
	}
	return
}

func (f publisherFixture) attempts(table string, count int) time.Time {
	f.t.Helper()
	at := f.Clock.Now().Add(-time.Second).Truncate(time.Microsecond)
	f.Exec(`insert into `+table+` (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`, at, count)
	return at
}

func (f publisherFixture) group(head string) {
	f.t.Helper()
	f.Exec(`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1,$2,'queue/main',$2)`, mergewindowtest.Repo, head)
}

func TestTheCheckRunJournalPostsAFinishedRunUnderItsName(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.Exec(`insert into check_run_verdicts (repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at)
		values ($1,$2,'merge-window',42,'success','Window decision','',$3)`, mergewindowtest.Repo, post.Head, f.Clock.Now())
	f.Exec(`insert into check_run_verdicts (repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,app_id)
		values ($1,$2,'Legion merge order',43,'success','Order decision','',$3,1)`, mergewindowtest.Repo, post.Head, f.Clock.Now())
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Created != 1 || len(writes) != 1 || writes[0].Name != publisherCheck || writes[0].Status != "completed" || writes[0].Conclusion != "failure" {
		t.Fatalf("want one finished Dispatch verification failure, got %+v, %+v", out, writes)
	}
	id, rev, app, conclusion, confirmed := f.row(post.Head)
	if id != writes[0].ID || rev != 17 || app != 1 || conclusion != "failure" || !confirmed {
		t.Fatalf("wrong publication: run=%d revision=%d app=%d conclusion=%s confirmed=%t", id, rev, app, conclusion, confirmed)
	}
	var windowID, orderID int64
	if err := f.Store.Pool.QueryRow(t.Context(), `select check_run_id from check_run_verdicts where repo=$1 and head_sha=$2 and check_name='merge-window'`,
		mergewindowtest.Repo, post.Head).Scan(&windowID); err != nil || windowID != 42 {
		t.Fatalf("verification changed the window's row: run=%d err=%v", windowID, err)
	}
	if err := f.Store.Pool.QueryRow(t.Context(), `select check_run_id from check_run_verdicts where repo=$1 and head_sha=$2 and check_name='Legion merge order'`,
		mergewindowtest.Repo, post.Head).Scan(&orderID); err != nil || orderID != 43 {
		t.Fatalf("verification changed the other named check's row: run=%d err=%v", orderID, err)
	}
}

func TestThePublisherPatchesTheTitleOfAnUnchangedConclusion(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	post.Title, post.Revision = "Different title", 18
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Patched != 1 || len(writes) != 2 || writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID || writes[1].Conclusion != "" || writes[1].Title != "Different title" {
		t.Fatalf("want an output-only patch, got %+v, %+v", out, writes)
	}
}

func TestThePublisherUpdatesTheConclusionOfItsRunInPlace(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	f.publish(post)
	post.Conclusion, post.Revision = "failure", 18
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Updated != 1 || len(writes) != 2 || writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID || writes[1].Status != "completed" || writes[1].Conclusion != "failure" {
		t.Fatalf("want an in-place conclusion update, got %+v, %+v", out, writes)
	}
	if id, rev, _, conclusion, confirmed := f.row(post.Head); id != writes[0].ID || rev != 18 || conclusion != "failure" || !confirmed {
		t.Fatalf("wrong updated publication: run=%d revision=%d conclusion=%s confirmed=%t", id, rev, conclusion, confirmed)
	}
}

func TestThePublisherCreatesARunForANewHead(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	post.Head = "2222222222222222222222222222222222222222"
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Created != 1 || len(writes) != 2 || writes[1].ID == writes[0].ID || writes[1].Head != post.Head {
		t.Fatalf("want a separate run for the new head, got %+v, %+v", out, writes)
	}
}

func TestThePublisherSkipsASupersededSuccess(t *testing.T) {
	for _, update := range []bool{false, true} {
		name := "create"
		if update {
			name = "update"
		}
		t.Run(name, func(t *testing.T) {
			f := newPublisher(t)
			post := f.post("failure")
			if update {
				f.publish(post)
			}
			before := f.GitHub.Attempts()
			post.Conclusion = "success"
			post.Current = func(context.Context, store.Queryer) (bool, error) { return false, nil }
			out := f.publish(post)
			if out.Superseded != 1 || f.GitHub.Attempts() != before {
				t.Fatalf("superseded success reached GitHub: %+v", out)
			}
			var charged int
			if err := f.Store.Pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts`).Scan(&charged); err != nil {
				t.Fatal(err)
			}
			if charged != before {
				t.Fatalf("superseded success changed the installation budget: got %d attempts, want %d", charged, before)
			}
		})
	}
}

func TestALostCreateOfTheCheckRunJournalIsFoundByItsExternalID(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: post.Head, Conclusion: post.Conclusion, Status: http.StatusBadGateway})
	if out := f.publish(post); out.Complete {
		t.Fatalf("lost create was considered complete: %+v", out)
	}
	f.Clock.Advance(time.Minute)
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || len(writes) != 1 || f.GitHub.PublicationReads() == 0 {
		t.Fatalf("lost create was not recovered: %+v, %+v", out, writes)
	}
	var externalID string
	if err := f.Store.Pool.QueryRow(t.Context(), `select head_sha || ':' || id from check_run_post_attempts where received_run_id=$1 and not unresolved`, writes[0].ID).Scan(&externalID); err != nil || writes[0].ExternalID != externalID {
		t.Fatalf("lost run did not match its journal's external ID: got %q want %q, err=%v", writes[0].ExternalID, externalID, err)
	}
	if id, rev, _, _, confirmed := f.row(post.Head); id != writes[0].ID || rev != 17 || !confirmed {
		t.Fatalf("wrong recovered run: id=%d revision=%d confirmed=%t", id, rev, confirmed)
	}
}

func TestBothJournalsShareTheInstallationBudget(t *testing.T) {
	for _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts"} {
		t.Run(table, func(t *testing.T) {
			f := newPublisher(t)
			post := f.post("failure")
			attemptedAt := f.attempts(table, 60)
			f.group(post.Head)
			if out := f.publish(post); !out.RetryAt.Equal(attemptedAt.Add(time.Minute)) || len(f.Posted()) != 0 {
				t.Fatalf("full installation budget did not refuse the publisher until the minute rolls: %+v", out)
			}
			f.Exec(`update ` + table + ` set attempted_at=now() - interval '1 second'`)
			if id, due, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1"); id != 0 || due.IsZero() || err != nil {
				t.Fatalf("the merge bot's budget did not count the attempts: id=%d due=%v err=%v", id, due, err)
			}
			f.Exec(`delete from ` + table + ` where id = (select min(id) from ` + table + `)`)
			if id, _, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1"); id == 0 || err != nil {
				t.Fatalf("the budget refused the 60th attempt, so it counts an attempt twice: id=%d err=%v", id, err)
			}
			f.Exec(`update ` + table + ` set attempted_at=now() - interval '2 hours'`)
			if id, _, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1"); id == 0 || err != nil {
				t.Fatalf("the budget refused an attempt after the hour: id=%d err=%v", id, err)
			}
			var old int
			if err := f.Store.Pool.QueryRow(t.Context(), `select (select count(*) from merge_window_post_attempts where attempted_at < now() - interval '1 hour')
				+ (select count(*) from check_run_post_attempts where attempted_at < now() - interval '1 hour')`).Scan(&old); err != nil || old != 0 {
				t.Fatalf("%d attempts older than the hour stand in the two tables, want none: %v", old, err)
			}
		})
	}
}

func TestAFirstCreateLeavesHalfTheBudgetToTheWindow(t *testing.T) {
	f := newPublisher(t)
	f.attempts("check_run_post_attempts", 30)
	if out := f.publish(f.post("failure")); out.RetryAt.IsZero() || len(f.Posted()) != 0 {
		t.Fatalf("first failure create spent the window's share: %+v", out)
	}
	f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '1 second'`)
	if id, _, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1"); id == 0 || err != nil {
		t.Fatalf("window could not reserve its share: id=%d err=%v", id, err)
	}
}

func TestThePublisherHoldsANewSuccessAfterALostCreate(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	f.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	f.publish(post)
	f.Clock.Advance(time.Second)
	out := f.publish(post)
	if out.Complete || out.RetryAt.IsZero() || f.GitHub.Attempts() != 1 {
		t.Fatalf("retried a success still in flight: %+v", out)
	}
	f.Clock.Advance(20 * time.Second)
	if out := f.publish(post); !out.Complete || out.Created != 1 || f.GitHub.Attempts() != 2 {
		t.Fatalf("hold did not end: %+v", out)
	}
}

func TestARowOfAnotherAppIsNoRunAfterTheAppSwitch(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	f.Exec(`update check_run_verdicts set app_id=42 where head_sha=$1`, post.Head)
	f.GitHub.SetRunApp(f.Posted()[0].ID, 42)
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Created != 1 || len(writes) != 2 || writes[1].Method != http.MethodPost || writes[1].ID == writes[0].ID {
		t.Fatalf("did not replace the old App's run: %+v, %+v", out, writes)
	}
}

func TestARowThatNamesNoAppIsARunOfTheServersApp(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	f.Exec(`update check_run_verdicts set app_id=0 where head_sha=$1`, post.Head)
	post.Title = "Another title"
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Created != 0 || len(writes) != 2 || writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID {
		t.Fatalf("a row with no App got another run: %+v, %+v", out, writes)
	}
	if _, _, app, _, _ := f.row(post.Head); app != 1 {
		t.Fatalf("the write after it left app_id %d, want the server's App 1", app)
	}
}

func TestAReplacementBacklogLeavesHalfTheBudget(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, app_id, posted_at)
		select $1, lpad(i::text,40,'0'), $2, i, 'success', '', '', 42, $3 from generate_series(1,1000) i`, mergewindowtest.Repo, publisherCheck, f.Clock.Now())
	posts := make([]mergewindow.HeadPost, 1001)
	for i := range posts[:1000] {
		posts[i] = post
		posts[i].Head = fmt.Sprintf("%040d", i+1)
	}
	posts[1000] = post
	f.group(post.Head)
	f.attempts("check_run_post_attempts", 30)
	out := f.publish(posts...)
	writes := f.Posted()
	if out.Complete || out.RetryAt.IsZero() || len(writes) != 1 || writes[0].Head != post.Head {
		t.Fatalf("replacement backlog took the merge group's share: %+v, %d writes", out, len(writes))
	}
	f.Exec(`update check_run_post_attempts set attempted_at=now() - interval '1 second'`)
	if id, _, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1"); id == 0 || err != nil {
		t.Fatalf("window could not reserve after replacement backlog: id=%d err=%v", id, err)
	}
}

// TestAnOrdinaryPatchLeavesHalfTheHourToAConclusionUpdate: with half of the hour's writes spent,
// a conclusion change at one head still posts, on the whole bound, while a title-only patch at
// another is refused with the time the half frees a write, so patches never take the writes a
// create or a conclusion change needs.
func TestAnOrdinaryPatchLeavesHalfTheHourToAConclusionUpdate(t *testing.T) {
	f := newPublisher(t)
	titled := f.post("success")
	changed := f.post("success")
	changed.Head = "2222222222222222222222222222222222222222"
	if out := f.publish(titled, changed); out.Created != 2 || !out.Complete {
		t.Fatalf("first runs: %+v", out)
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
		f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour)
	titled.Title = "Updated output"
	changed.Conclusion = "failure"
	out := f.publish(titled, changed)
	writes := f.Posted()
	if out.Created+out.Updated != 1 || out.Patched != 0 || out.Complete || out.RetryAt.IsZero() || len(writes) != 3 || writes[2].Head != changed.Head {
		t.Fatalf("a title patch took a write of the creates' half: %+v, writes=%+v", out, writes)
	}
}

// TestACorrectedSuccessIsNotHeldBehindAFailureTitlePatch (the quality review's
// TestProbeCorrectedSuccessBehindAFailureTitlePatch): with half of the hour's writes spent, a
// title-only patch of a failure, which sorts before a success, is refused, and a conclusion
// change to success at another head still posts on the whole bound: a refused half-bound write
// never stops a write the whole bound admits.
func TestACorrectedSuccessIsNotHeldBehindAFailureTitlePatch(t *testing.T) {
	f := newPublisher(t)
	titled := f.post("failure")
	changed := f.post("failure")
	changed.Head = "2222222222222222222222222222222222222222"
	if out := f.publish(titled, changed); out.Created != 2 || !out.Complete {
		t.Fatalf("first runs: %+v", out)
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
		f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour)
	titled.Title = "Updated output"
	changed.Conclusion = "success"
	out := f.publish(titled, changed)
	writes := f.Posted()
	if out.Created+out.Updated != 1 || out.Patched != 0 || out.Complete || out.RetryAt.IsZero() || len(writes) != 3 || writes[2].Head != changed.Head || writes[2].Conclusion != "success" {
		t.Fatalf("a refused title patch held back a conclusion change: %+v, writes=%+v", out, writes)
	}
}

// TestALiveGroupsOutputPatchReservesAtTheFullBound: a live merge group's run keeps the whole
// bound for every write, a patch of its output included, so with half of the hour's writes spent
// the patch of an existing group run still posts.
func TestALiveGroupsOutputPatchReservesAtTheFullBound(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.group(post.Head)
	if out := f.publish(post); out.Created != 1 || !out.Complete {
		t.Fatalf("the group's first run: %+v", out)
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
		f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour)
	post.Title = "Updated output"
	out := f.publish(post)
	if writes := f.Posted(); out.Patched != 1 || !out.Complete || len(writes) != 2 || writes[1].Method != http.MethodPatch {
		t.Fatalf("a live group's output patch waited for the half bound: %+v, writes=%+v", out, writes)
	}
}

// TestAnOrdinaryPatchNeverReservesAboveTheHalf: with the attempts of the last hour held at the
// half bound, a title-only patch is refused, and still is at 59 minutes, at 61 and two hours on:
// an ordinary patch reserves within the half however long it waits.
func TestAnOrdinaryPatchNeverReservesAboveTheHalf(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	if out := f.publish(post); out.Created != 1 || !out.Complete {
		t.Fatalf("first run: %+v", out)
	}
	half := func() {
		f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
			f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour)
	}
	half()
	post.Title = "Updated output"
	if out := f.publish(post); out.Patched != 0 || out.RetryAt.IsZero() {
		t.Fatalf("a title patch on a full half: %+v", out)
	}
	for _, step := range []struct {
		wait time.Duration
		half bool
	}{{59 * time.Minute, true}, {2 * time.Minute, false}, {59 * time.Minute, true}} {
		f.Clock.Advance(step.wait)
		if step.half {
			half()
		}
		if out := f.publish(post); out.Patched != 0 || out.RetryAt.IsZero() {
			t.Fatalf("a title patch on a full half at %s: %+v, writes=%+v", f.Clock.Now(), out, f.Posted())
		}
	}
}

// TestAnOldTitlePatchLeavesTheNextPassesGroupCreateItsSlot (the deep review's two-pass probe at
// 59374646): a title patch the half refused an hour ago, at one attempt short of the hour's
// bound, is refused again, so the merge group's success of the next publish takes the last
// attempt of the hour.
func TestAnOldTitlePatchLeavesTheNextPassesGroupCreateItsSlot(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	if out := f.publish(post); out.Created != 1 || !out.Complete {
		t.Fatalf("first run: %+v", out)
	}
	spend := func(n int) {
		f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
			f.Clock.Now().Add(-10*time.Minute), n)
	}
	spend(mergewindow.CapWaitPostsPerHour)
	post.Title = "Updated output"
	if out := f.publish(post); out.Patched != 0 || out.RetryAt.IsZero() {
		t.Fatalf("a title patch on a full half: %+v", out)
	}
	f.Clock.Advance(61 * time.Minute)
	spend(mergewindow.PostsPerHour - 1)
	if out := f.publish(post); out.Patched != 0 || out.RetryAt.IsZero() {
		t.Fatalf("an hour-old title patch at %d attempts of the hour: %+v, writes=%+v", mergewindow.PostsPerHour-1, out, f.Posted())
	}
	group := f.post("success")
	group.Head = "2222222222222222222222222222222222222222"
	f.group(group.Head)
	if out := f.publish(group); out.Created != 1 {
		t.Fatalf("the next publish's group success at %d attempts of the hour: %+v, writes=%+v", mergewindow.PostsPerHour-1, out, f.Posted())
	}
}

func stalePatches(f publisherFixture) (older, newer mergewindow.HeadPost) {
	f.t.Helper()
	older = f.post("success")
	if out := f.publish(older); out.Created != 1 || !out.Complete {
		f.t.Fatalf("the older run: %+v", out)
	}
	f.Clock.Advance(10 * time.Minute)
	newer = f.post("failure")
	newer.Head = "2222222222222222222222222222222222222222"
	if out := f.publish(older, newer); out.Created != 1 || !out.Complete {
		f.t.Fatalf("the newer run: %+v", out)
	}
	f.Clock.Advance(10 * time.Minute)
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
		f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour-3)
	older.Title, newer.Title = "Updated output", "Updated output"
	return older, newer
}

// TestTheHalfPatchesTheRunPostedLongestAgoFirst: with one attempt of the half left, the title
// patch of the run posted longest ago posts, and the newer run's waits, though the newer is a
// failure, which goes first among patches posted at once.
func TestTheHalfPatchesTheRunPostedLongestAgoFirst(t *testing.T) {
	f := newPublisher(t)
	older, newer := stalePatches(f)
	out := f.publish(older, newer)
	if writes := f.Posted(); out.Patched != 1 || out.Complete || len(writes) != 3 || writes[2].Head != older.Head {
		t.Fatalf("one attempt of the half, want the older run patched: %+v, writes=%+v", out, writes)
	}
}

// TestAnotherPublisherPatchesTheRunPostedLongestAgoFirst: a publisher with no memory of the
// first's publishes, as another replica of the server, orders the half by the posting times the
// database holds, so with one attempt of the half left it too patches the run posted longest ago.
func TestAnotherPublisherPatchesTheRunPostedLongestAgoFirst(t *testing.T) {
	f := newPublisher(t)
	older, newer := stalePatches(f)
	other := f
	other.publisher = &mergewindow.CheckPublisher{Pool: f.publisher.Pool, GitHub: f.publisher.GitHub,
		CheckName: f.publisher.CheckName, Tables: f.publisher.Tables, Clock: f.publisher.Clock}
	out := other.publish(older, newer)
	if writes := f.Posted(); out.Patched != 1 || out.Complete || len(writes) != 3 || writes[2].Head != older.Head {
		t.Fatalf("one attempt of the half, another publisher, want the older run patched: %+v, writes=%+v", out, writes)
	}
}

// TestARefusalLogsTheAttemptsOfTheMinuteAndTheHour: the line of a refused write gives the
// installation's attempts of the last minute and of the last hour that the reservation read found,
// so a reader of the log tells a refusal at the half from one at the whole bound.
func TestARefusalLogsTheAttemptsOfTheMinuteAndTheHour(t *testing.T) {
	f := newPublisher(t)
	var logged bytes.Buffer
	f.publisher.Log = slog.New(slog.NewTextHandler(&logged, nil))
	post := f.post("failure")
	if out := f.publish(post); out.Created != 1 || !out.Complete {
		t.Fatalf("first run: %+v", out)
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,$2)`,
		f.Clock.Now().Add(-10*time.Minute), mergewindow.CapWaitPostsPerHour-3)
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1,2)`,
		f.Clock.Now().Add(-30*time.Second))
	post.Title = "Updated output"
	if out := f.publish(post); out.Patched != 0 || out.RetryAt.IsZero() {
		t.Fatalf("a title patch on a full half: %+v", out)
	}
	want := fmt.Sprintf("minute_attempts=3 hour_attempts=%d", mergewindow.CapWaitPostsPerHour)
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "check-write budget refused") {
			if !strings.Contains(line, want) {
				t.Fatalf("the refusal logged %q, want %s", line, want)
			}
			return
		}
	}
	t.Fatalf("no refusal logged:\n%s", logged.String())
}

func TestAGroupCommitsCreateReservesAtTheFullBound(t *testing.T) {
	f := newPublisher(t)
	patch := f.post("failure")
	f.publish(patch)
	patch.Title = "Updated output"
	group := f.post("failure")
	group.Head = "2222222222222222222222222222222222222222"
	f.group(group.Head)
	f.attempts("check_run_post_attempts", 58)
	out := f.publish(patch, group)
	writes := f.Posted()
	if out.Created != 1 || out.Patched != 0 || out.RetryAt.IsZero() || len(writes) != 2 || writes[1].Head != group.Head {
		t.Fatalf("live group blocked below the full budget: %+v, writes=%+v", out, writes)
	}
}

func TestThePublisherRefusesDuplicateHeadsBeforeWriting(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	other := post
	other.Head = "2222222222222222222222222222222222222222"
	lease, err := f.Store.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	out, err := f.publisher.Publish(t.Context(), lease, mergewindowtest.Repo, []mergewindow.HeadPost{other, post, post})
	if err == nil || out != (mergewindow.PublishOutcome{}) || f.Attempts() != 0 || f.CheckMints(mergewindowtest.Repo) != 0 {
		t.Fatalf("duplicate heads must refuse the whole batch before a GitHub call: %+v, writes=%d, err=%v", out, f.Attempts(), err)
	}
	var rows int
	if err := lease.QueryRow(t.Context(), `select (select count(*) from check_run_verdicts) +
		(select count(*) from check_run_post_attempts)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rejected batch left %d journal rows: %v", rows, err)
	}
}

func TestADestroyedMergeGroupUsesTheHalfBudget(t *testing.T) {
	for _, state := range []string{"live", "destroyed"} {
		t.Run(state, func(t *testing.T) {
			f := newPublisher(t)
			post := f.post("failure")
			f.group(post.Head)
			if state == "destroyed" {
				f.Exec(`update merge_window_merge_groups set destroyed_at=now() where repo=$1 and head_sha=$2`, mergewindowtest.Repo, post.Head)
			}
			at := f.attempts("check_run_post_attempts", mergewindow.CapWaitPostsPerMinute)
			out := f.publish(post)
			if state == "destroyed" {
				if out.Complete || out.Created != 0 || f.Attempts() != 0 || !out.RetryAt.Equal(at.Add(time.Minute)) {
					t.Fatalf("a destroyed group's commit took the full limit: %+v, writes=%d", out, f.Attempts())
				}
			} else if !out.Complete || out.Created != 1 || f.Attempts() != 1 {
				t.Fatalf("a live group's commit waited at the half limit: %+v, writes=%d", out, f.Attempts())
			}
		})
	}
}

func TestThePublisherRetriesALostConclusionUpdateInPlace(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	f.publish(post)
	f.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
	post.Conclusion, post.Revision = "failure", 18
	if out := f.publish(post); out.Complete || out.Updated != 0 || f.Attempts() != 2 {
		t.Fatalf("a lost conclusion update was taken as complete: %+v, writes=%d", out, f.Attempts())
	}
	f.Clock.Advance(time.Minute)
	out := f.publish(post)
	writes := f.Posted()
	if out.Updated != 1 || len(writes) != 2 || f.Attempts() != 3 || writes[1].Method != http.MethodPatch ||
		writes[1].ID != writes[0].ID || writes[1].Status != "completed" || writes[1].Conclusion != "failure" {
		t.Fatalf("retry of the lost conclusion update did not patch the same run: %+v, writes=%+v", out, writes)
	}
	f.Clock.Advance(10 * time.Minute)
	if out := f.publish(post); !out.Complete || f.Attempts() != 3 {
		t.Fatalf("the settled update was not kept: %+v, writes=%d", out, f.Attempts())
	}
	if id, rev, _, conclusion, confirmed := f.row(post.Head); id != writes[0].ID || rev != 18 || conclusion != "failure" || !confirmed {
		t.Fatalf("wrong recovered publication: run=%d revision=%d conclusion=%s confirmed=%t", id, rev, conclusion, confirmed)
	}
}

func TestOrdinaryFirstRunsStayUnderHalfTheHour(t *testing.T) {
	f := newPublisher(t)
	old := f.Clock.Now().Add(-30 * time.Minute).Truncate(time.Microsecond)
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1, $2)`,
		old, mergewindow.CapWaitPostsPerHour)
	ordinary := f.post("failure")
	group := f.post("failure")
	group.Head = "3333333333333333333333333333333333333333"
	f.group(group.Head)
	out := f.publish(ordinary)
	if out.Created != 0 || !out.RetryAt.Equal(old.Add(time.Hour)) || f.Attempts() != 0 {
		t.Fatalf("an ordinary first run went past half the hour: %+v, attempts=%d, want retry %v", out, f.Attempts(), old.Add(time.Hour))
	}
	if out := f.publish(group); out.Created != 1 {
		t.Fatalf("a live group's first run waited at half the hour: %+v", out)
	}
}

func TestThePublisherCreatesSuccessesFirst(t *testing.T) {
	f := newPublisher(t)
	f.attempts("check_run_post_attempts", mergewindow.CapWaitPostsPerMinute-1)
	failure := f.post("failure")
	success := f.post("success")
	success.Head = "4444444444444444444444444444444444444444"
	out := f.publish(failure, success)
	writes := f.Posted()
	if out.Created != 1 || len(writes) != 1 || writes[0].Head != success.Head || writes[0].Conclusion != "success" {
		t.Fatalf("the one free first run did not go to the success: %+v, writes=%+v", out, writes)
	}
}

func TestASummaryChangeAlonePatchesTheOutput(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	post.Summary = "Different evidence"
	out := f.publish(post)
	writes := f.Posted()
	if out.Patched != 1 || len(writes) != 2 || writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID ||
		writes[1].Conclusion != "" || writes[1].Summary != "Different evidence" || writes[1].Title != writes[0].Title {
		t.Fatalf("want an output-only patch of the summary, got %+v, %+v", out, writes)
	}
}

func TestAConclusionUpdateUsesTheFullLimit(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	f.publish(post)
	f.attempts("check_run_post_attempts", mergewindow.CapWaitPostsPerMinute)
	post.Conclusion, post.Revision = "failure", 18
	if out := f.publish(post); !out.Complete || out.Updated != 1 {
		t.Fatalf("a conclusion update waited at half the limit: %+v", out)
	}
}

func TestThePublisherChecksSuccessAfterJournaling(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	post.Current = func(ctx context.Context, q store.Queryer) (bool, error) {
		var journaled bool
		err := q.QueryRow(ctx, `select exists (select 1 from check_run_post_attempts where head_sha=$1 and unresolved)`, post.Head).Scan(&journaled)
		return journaled, err
	}
	if out := f.publish(post); out.Created != 1 || out.Superseded != 0 {
		t.Fatalf("the success was judged before its write was journaled: %+v", out)
	}
}

func TestThePublisherBacksOffAfterAMintRefusal(t *testing.T) {
	f := newPublisher(t)
	f.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
	post := f.post("failure")
	out, err := f.tryPublish(post)
	if err == nil || out.RetryAt.IsZero() || f.Attempts() != 0 {
		t.Fatalf("a refused mint: %+v, err=%v", out, err)
	}
	again, err := f.tryPublish(post)
	if err == nil || !again.RetryAt.Equal(out.RetryAt) || f.CheckMints(mergewindowtest.Repo) != 1 || f.Attempts() != 0 {
		t.Fatalf("a call inside the mint backoff minted again: %+v, err=%v, mints=%d", again, err, f.CheckMints(mergewindowtest.Repo))
	}
	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	if after := f.publish(post); after.Created != 1 || f.CheckMints(mergewindowtest.Repo) != 2 {
		t.Fatalf("after the backoff: %+v, mints=%d", after, f.CheckMints(mergewindowtest.Repo))
	}
}

func TestThePublisherReturnsTheWriteRateLimitWait(t *testing.T) {
	f := newPublisher(t)
	f.RefuseWritesWithBody(http.MethodPost, http.StatusForbidden, 1,
		`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	before := f.Clock.Now()
	out := f.publish(f.post("failure"))
	if out.Created != 0 || out.Complete || out.RetryAt.Before(before.Add(59*time.Second)) {
		t.Fatalf("a rate-limited write did not answer GitHub's wait: %+v", out)
	}
	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	if after := f.publish(f.post("failure")); after.Created != 1 {
		t.Fatalf("after the limit: %+v", after)
	}
}

func TestPublisherObservationKeepsTheReadAllowance(t *testing.T) {
	f := newPublisher(t)
	posts := make([]mergewindow.HeadPost, 61)
	for i := range posts {
		posts[i] = f.post("failure")
		posts[i].Head = fmt.Sprintf("%040x", i+100)
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run)
		select 'installation:1', $1, $2, lpad(to_hex(i+100), 40, '0'), $3, true, true from generate_series(0, 60) i`,
		f.Clock.Now().Add(-3*time.Minute), mergewindowtest.Repo, publisherCheck)
	out := f.publish(posts...)
	if reads := f.PublicationRequests(); reads > 60 || reads == 0 || out.Complete {
		t.Fatalf("observation read %d times for 61 unresolved heads, want 1..60 and an incomplete call: %+v", reads, out)
	}
}

func TestTheHourCountsBothPublicationJournals(t *testing.T) {
	f := newPublisher(t)
	old := f.Clock.Now().Add(-30 * time.Minute).Truncate(time.Microsecond)
	f.Exec(`insert into merge_window_post_attempts (installation, attempted_at) select 'installation:1', $1 from generate_series(1, $2)`,
		old, mergewindow.CapWaitPostsPerHour-1)
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', $1, $2)`,
		old, publisherCheck)
	if out := f.publish(f.post("failure")); out.Created != 0 || !out.RetryAt.Equal(old.Add(time.Hour)) || f.Attempts() != 0 {
		t.Fatalf("the combined hourly budget did not stop an ordinary first run: %+v, writes=%d", out, f.Attempts())
	}
	f.Exec(`insert into check_run_post_attempts (installation, attempted_at, check_name) select 'installation:1', $1, $2 from generate_series(1, $3)`,
		old, publisherCheck, mergewindow.PostsPerHour-mergewindow.CapWaitPostsPerHour)
	id, due, err := mergewindow.ReserveCheckWrite(t.Context(), f.Store.Pool, "installation:1")
	if id != 0 || err != nil || !due.Equal(old.Add(time.Hour)) {
		t.Fatalf("the full combined hourly budget did not hold the window: id=%d due=%v err=%v", id, due, err)
	}
}

func TestThePublisherReusesItsChecksToken(t *testing.T) {
	f := newPublisher(t)
	first := f.post("failure")
	second := first
	second.Head = "6666666666666666666666666666666666666666"
	f.publish(first)
	f.publish(second)
	if n := f.CheckMints(mergewindowtest.Repo); n != 1 || len(f.Posted()) != 2 {
		t.Fatalf("two calls minted %d checks tokens (want 1) for %d writes", n, len(f.Posted()))
	}
}

func TestThePublisherChecksASuccessUpdateAfterJournaling(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.publish(post)
	post.Conclusion, post.Revision = "success", 18
	post.Current = func(ctx context.Context, q store.Queryer) (bool, error) {
		var journaled bool
		err := q.QueryRow(ctx, `select exists (select 1 from check_run_post_attempts
			where head_sha=$1 and unresolved and not creates_run)`, post.Head).Scan(&journaled)
		return journaled, err
	}
	out := f.publish(post)
	writes := f.Posted()
	if out.Updated != 1 || out.Superseded != 0 || len(writes) != 2 ||
		writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID || writes[1].Conclusion != "success" {
		t.Fatalf("the success update did not patch the original run after journaling: %+v, writes=%+v", out, writes)
	}
}

func TestAConclusionUpdateSendsTheNewOutput(t *testing.T) {
	f := newPublisher(t)
	post := f.post("success")
	post.Title, post.Summary = "Ready", "all pass"
	f.publish(post)
	post.Conclusion, post.Title, post.Summary, post.Revision = "failure", "Blocked", "k1 fails", 18
	out := f.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Updated != 1 || len(writes) != 2 ||
		writes[1].Method != http.MethodPatch || writes[1].ID != writes[0].ID || writes[1].Conclusion != "failure" ||
		writes[1].Title != "Blocked" || writes[1].Summary != "k1 fails" {
		t.Fatalf("the conclusion update did not carry the new output: %+v, writes=%+v", out, writes)
	}
}

func TestThePublisherHoldsAHeadAfterALostFailureCreate(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	f.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	f.publish(post)
	f.Clock.Advance(time.Second)
	out := f.publish(post)
	if out.Complete || out.RetryAt.IsZero() || f.GitHub.Attempts() != 1 {
		t.Fatalf("created a second run while the first create could still land: %+v, writes=%d", out, f.GitHub.Attempts())
	}
	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	if out := f.publish(post); !out.Complete || out.Created != 1 || f.GitHub.Attempts() != 2 {
		t.Fatalf("hold did not end: %+v, writes=%d", out, f.GitHub.Attempts())
	}
}

func TestThePublisherRepairsFailureAfterALostSuccessUpdate(t *testing.T) {
	f := newPublisher(t)
	failure := f.post("failure")
	f.publish(failure)
	run := f.Posted()[0].ID
	success := failure
	success.Conclusion, success.Revision, success.Title = "success", 18, "Ready"
	f.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
	f.publish(success)

	f.Clock.Advance(5 * time.Second)
	failure.Revision = 19
	out := f.publish(failure)
	if out.Updated != 1 || out.Complete || out.RetryAt.IsZero() {
		t.Fatalf("failure must post now and stay owed until the lost success settles: %+v", out)
	}
	f.Clock.Advance(3 * time.Second)
	f.LandLatePatch(mergewindowtest.PostedCheckRun{Method: http.MethodPatch, ID: run, Name: publisherCheck,
		Head: failure.Head, Status: "completed", Conclusion: "success", Title: success.Title, Summary: success.Summary})

	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	out = f.publish(failure)
	writes := f.Posted()
	if !out.Complete || out.Updated != 1 || len(writes) != 4 || writes[3].ID != run || writes[3].Conclusion != "failure" {
		t.Fatalf("retry did not restore failure on run %d: %+v, writes=%+v", run, out, writes)
	}
}

func TestALostOutputPatchKeepsSuccessOwedUntilItSettles(t *testing.T) {
	f := newPublisher(t)
	blocked := f.post("failure")
	f.publish(blocked)
	run := f.Posted()[0].ID
	blocked.Title = "Blocked"
	f.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
	f.publish(blocked)

	f.Clock.Advance(5 * time.Second)
	ready := blocked
	ready.Conclusion, ready.Title, ready.Revision = "success", "Ready", 18
	out := f.publish(ready)
	if out.Complete || out.RetryAt.IsZero() || out.Updated != 0 || f.Attempts() != 2 {
		t.Fatalf("sent success while the lost output patch could still land: %+v, writes=%d", out, f.Attempts())
	}
	f.Clock.Advance(3 * time.Second)
	f.LandLatePatch(mergewindowtest.PostedCheckRun{Method: http.MethodPatch, ID: run, Name: publisherCheck,
		Head: blocked.Head, Title: blocked.Title, Summary: blocked.Summary})

	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	out = f.publish(ready)
	writes := f.Posted()
	if !out.Complete || out.Updated != 1 || len(writes) != 3 || writes[2].ID != run ||
		writes[2].Title != "Ready" || writes[2].Conclusion != "success" {
		t.Fatalf("retry did not write the new success on run %d: %+v, writes=%+v", run, out, writes)
	}
}

func TestThePublisherRefusesABatchWithAnUncheckedSuccess(t *testing.T) {
	f := newPublisher(t)
	first := f.post("failure")
	f.publish(first)
	first.Title = "New failure detail"
	success := f.post("success")
	success.Head = "2222222222222222222222222222222222222222"
	success.Current = nil
	out, err := f.tryPublish(first, success)
	if err == nil || out != (mergewindow.PublishOutcome{}) || f.Attempts() != 1 {
		t.Fatalf("batch with an unchecked success must be refused before a write: %+v, writes=%d, err=%v", out, f.Attempts(), err)
	}
	var attempts, verdicts int
	if err := f.Store.Pool.QueryRow(t.Context(), `select (select count(*) from check_run_post_attempts),
		(select count(*) from check_run_verdicts)`).Scan(&attempts, &verdicts); err != nil || attempts != 1 || verdicts != 1 {
		t.Fatalf("rejected batch changed the journal: attempts=%d verdicts=%d err=%v", attempts, verdicts, err)
	}
}

func TestACutOffNamedCreateLeavesItsHold(t *testing.T) {
	f := newPublisher(t)
	post := f.post("failure")
	arrived, release, applied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	f.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{
		Head: post.Head, Conclusion: post.Conclusion,
		Before: func() {
			close(arrived)
			<-release
		},
		After: func() { close(applied) },
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lease, err := f.Store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer lease.Release()
		_, _ = f.publisher.Publish(ctx, lease, mergewindowtest.Repo, []mergewindow.HeadPost{post})
	}()
	wait := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(30 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	wait("the create to reach GitHub", arrived)
	cancel()
	wait("the cut-off publisher to return", done)

	f.Clock.Advance(time.Second)
	successor := f
	successor.publisher = &mergewindow.CheckPublisher{Pool: f.Store.Pool, GitHub: f.publisher.GitHub,
		CheckName: publisherCheck, Tables: mergewindow.CheckRunTables, Clock: f.Clock}
	out := successor.publish(post)
	if out.Created != 0 || out.Complete || out.RetryAt.IsZero() || f.Attempts() != 1 {
		t.Fatalf("the successor wrote while the cut-off create could still land: %+v, writes=%d", out, f.Attempts())
	}

	unblock()
	wait("GitHub to apply the cut-off create", applied)
	f.Clock.Advance(out.RetryAt.Sub(f.Clock.Now()) + time.Second)
	out = successor.publish(post)
	writes := f.Posted()
	if !out.Complete || out.Created != 0 || len(writes) != 1 || writes[0].Method != http.MethodPost {
		t.Fatalf("the successor did not adopt the original run: %+v, writes=%+v", out, writes)
	}
	if id, _, _, _, confirmed := f.row(post.Head); !confirmed || id != writes[0].ID {
		t.Fatalf("journal did not confirm the original run %d: run=%d confirmed=%t", writes[0].ID, id, confirmed)
	}
}

// The publisher's reads and writes can outlast its check token, so it renews a token in its last
// minute before each write. Here the token enters its last minute while the publisher creates the
// first of two runs, so the second carries a new one. Where GitHub refuses the new one, the second
// is not sent and leaves no attempt, and the publisher answers the mint's error and retry time, as
// at its start, and mints nothing more until that time.
func TestThePublisherRenewsItsTokenBeforeEachWrite(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			t.Parallel()
			f := newPublisher(t)
			f.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			f.publisher.Clock = f.Clock
			f.DateTokensOn(f.Clock.Now)
			start := f.Clock.Now()
			f.publish(f.post("failure"))
			old := f.Posted()[0].Token
			first, second := f.post("failure"), f.post("failure")
			first.Head, second.Head = strings.Repeat("2", 40), strings.Repeat("3", 40)
			f.Clock.Set(start.Add(58*time.Minute + 55*time.Second))
			f.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: first.Head, Conclusion: first.Conclusion, After: func() {
				f.Clock.Advance(10 * time.Second)
				if refused {
					f.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
				}
			}})
			out, err := f.tryPublish(first, second)
			writes := f.Posted()
			if !refused {
				if err != nil || out.Created != 2 || len(writes) != 3 {
					t.Fatalf("two creates: %+v, writes=%d, err=%v", out, len(writes), err)
				}
				if writes[1].Token != old || writes[2].Token == old || !f.Minted(writes[2].Token) {
					t.Fatalf("the creates carried the token of the first call, which ends within the minute: %t and %t, want it on the first alone and a token the fake minted on the second",
						writes[1].Token == old, writes[2].Token == old)
				}
				return
			}
			if err == nil || out.Created != 1 || out.Complete || !out.RetryAt.After(f.Clock.Now()) || len(writes) != 2 {
				t.Fatalf("a refused renewal before the second create: %+v, writes=%d, err=%v; want one create, the mint's error and a later retry time", out, len(writes), err)
			}
			var attempts int
			if err := f.Store.Pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts where head_sha = $1`, second.Head).Scan(&attempts); err != nil || attempts != 0 {
				t.Fatalf("the refused renewal left %d attempts at the second head (%v), want none", attempts, err)
			}
			again, err := f.tryPublish(second)
			if err == nil || !again.RetryAt.Equal(out.RetryAt) || f.CheckMints(mergewindowtest.Repo) != 2 || len(f.Posted()) != 2 {
				t.Fatalf("a call inside the mint backoff: %+v, err=%v, mints=%d, writes=%d", again, err, f.CheckMints(mergewindowtest.Repo), len(f.Posted()))
			}
		})
	}
}

// The publisher answers a refused renewal of its token before it reads back a write with the
// mint's error and retry time at once, as it answers a refused renewal before a write, so no later
// step of the call can answer in their place. Here the token the call mints at its start enters its
// last minute at once, GitHub refuses the renewal before the read-back of a create that got no
// clear answer, and the decision check of a kept success would end the call's context, as a later
// database error would end the call. Negative control: planning on after the refused renewal, as
// before, answers only the error of the ended context, with no retry time, and the test fails.
func TestThePublisherStopsAtARefusedRenewalBeforeAReadBack(t *testing.T) {
	t.Parallel()
	c := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	var armed atomic.Bool
	var github *mergewindowtest.GitHub
	github, client := mergewindowtest.NewPublicationGitHub(t, githubapp.WithHTTPClient(&http.Client{Transport: &afterFirst{
		next: http.DefaultTransport,
		match: func(r *http.Request) bool {
			return armed.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens")
		},
		then: func() {
			c.Advance(59*time.Minute + 30*time.Second)
			github.RefuseCheckMints(mergewindowtest.Repo, http.StatusBadGateway, 1)
		},
	}}))
	db := storetest.Open(t)
	f := publisherFixture{GitHub: github, Store: db, Clock: c, t: t, publisher: &mergewindow.CheckPublisher{
		Pool: db.Pool, GitHub: client, CheckName: publisherCheck, Tables: mergewindow.CheckRunTables, Clock: c,
	}}
	f.DateTokensOn(c.Now)
	start := c.Now()
	kept := f.post("success")
	f.publish(kept)
	unclear := f.post("failure")
	unclear.Head = strings.Repeat("2", 40)
	f.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	if out, _ := f.tryPublish(unclear); out.Created != 0 {
		t.Fatalf("the create GitHub answered with a 502: %+v, want none created", out)
	}
	var attempts int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from check_run_post_attempts where head_sha = $1 and unresolved`, unclear.Head).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("the create GitHub answered with a 502 left %d unresolved attempts (%v), want one", attempts, err)
	}
	c.Set(start.Add(59*time.Minute + 30*time.Second))
	armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	consulted := false
	kept.Revision++
	kept.Current = func(context.Context, store.Queryer) (bool, error) {
		consulted = true
		cancel()
		return true, nil
	}
	lease, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	mints, writes := f.CheckMints(mergewindowtest.Repo), f.Attempts()
	out, err := f.publisher.Publish(ctx, lease, mergewindowtest.Repo, []mergewindow.HeadPost{kept, unclear})
	var status *githubapp.StatusError
	if !errors.As(err, &status) || status.Status != http.StatusBadGateway || !out.RetryAt.After(c.Now()) || out.Created != 0 || out.Complete {
		t.Fatalf("a refused renewal before the read-back: %+v, err=%v; want the mint's 502 and a retry time after %s", out, err, c.Now().Format(time.RFC3339Nano))
	}
	if consulted || f.Attempts() != writes || f.CheckMints(mergewindowtest.Repo) != mints+2 {
		t.Fatalf("after the refused renewal the call consulted the decision check (%t), sent %d writes, want none, and made %d mints, want the one at its start and the refused one",
			consulted, f.Attempts()-writes, f.CheckMints(mergewindowtest.Repo)-mints)
	}
}
