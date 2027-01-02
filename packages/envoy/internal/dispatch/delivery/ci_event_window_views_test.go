package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const viewsRepo = "acme/widgets"

func (r *ciRig) runViews(intake *CIIntake, window CIWindow, met *metrics.Registry) {
	r.t.Helper()
	intake.views = newWindowViews(window, r.pool, r.tuning.log, met)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.views.run(ctx)
	}()
	r.t.Cleanup(func() {
		cancel()
		testwait.Receive(r.t, "the worker of the views to stop", done)
	})
}

func (r *ciRig) viewWaits() (count, seconds float64) {
	r.t.Helper()
	const name = "envoy_dispatch_ci_intake_view_wait_seconds"
	for line := range strings.Lines(r.metric(name)) {
		field, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		number, err := strconv.ParseFloat(value, 64)
		switch {
		case err != nil:
		case field == name+"_count":
			count = number
		case field == name+"_sum":
			seconds = number
		}
	}
	return count, seconds
}

func seedViewedPull(t *testing.T, ctx context.Context, pool *store.Pool, head string) CIWindow {
	t.Helper()
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, head)
	cieventstest.ServeForTest(t, pool)
	return CIWindow{Repos: []string{viewsRepo}}
}

func holdViewWrites(t *testing.T, ctx context.Context, pool *store.Pool) (holder pgx.Tx, release func()) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { rollbackOnItsOwnContext(ctx, tx) })
	t.Cleanup(release)
	if _, err := tx.Exec(ctx, `lock table pull_request_event_window_checks in share mode`); err != nil {
		t.Fatal(err)
	}
	return tx, release
}

func awaitHeldViewWrite(t *testing.T, ctx context.Context, holder pgx.Tx) {
	t.Helper()
	testwait.Until(t, "the worker to wait for its write of the view", func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
}

func ciOKStatus(t *testing.T, head, state string, n int) contracts.Envelope {
	t.Helper()
	delivery := "ci-ok-" + head[len(head)-4:] + "-" + string(rune('a'+n))
	body := windowStatusBody(head, state, uint64(9000+n), time.Now().UTC().Truncate(time.Second).Add(time.Duration(n-10)*time.Second))
	body["context"] = "ci-ok"
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	e := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubStatusKind, Delivery: delivery, Body: body}, data)
	e.Topic = contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "widgets", contracts.GithubStatusKind, state))
	return e
}

func awaitCIOK(t *testing.T, ctx context.Context, pool *store.Pool, head string, generation uint64) {
	t.Helper()
	testwait.Until(t, "the view of #7 to hold ci-ok passed", func() (cievents.WindowChecks, bool) {
		view, held := windowViewRow(t, ctx, pool, viewsRepo, 7, head)
		return view, held && view.Passed["ci-ok"] != "" && view.Generation >= generation
	})
}

// The view of a head is written after the batches that changed it committed, once for all of
// them. Five batches change one head while the worker cannot write: the loop applies each, the
// head is noted once, and then one view is written, which holds the newest status. The head's wait
// counts once, from the first batch on, although the first write was refused as older than the record.
// Mutants: the loop writes the view before its next batch (the second status is never applied); a
// refused write counts as the end of the wait (two waits are counted).
func TestAHeadIsViewedOnceForManyBatches(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, head := t.Context(), repairSHA(901)
	window := seedViewedPull(t, ctx, r.pool, head)
	if _, err := r.pool.Exec(ctx, `
		create table view_writes (at timestamptz not null default clock_timestamp());
		create function count_view_write() returns trigger language plpgsql as $$ begin insert into view_writes default values; return null; end $$;
		create trigger count_view_write after insert or update on pull_request_event_window_checks for each row execute function count_view_write()`); err != nil {
		t.Fatal(err)
	}
	holder, release := holdViewWrites(t, ctx, r.pool)
	startWindowIntake(r, window)
	var last uint64
	var notedBy time.Time
	for i, state := range []string{"pending", "failure", "pending", "failure", "success"} {
		last = r.publish(ciOKStatus(t, head, state, i))
		r.awaitApplied(last)
		if i == 0 {
			awaitHeldViewWrite(t, ctx, holder)
			notedBy = time.Now()
		}
	}
	if noted := r.metricValue("envoy_dispatch_ci_intake_noted_heads"); noted != "1" {
		t.Errorf("%s heads are noted while the worker is held, want 1", noted)
	}
	held := time.Since(notedBy)
	release()
	awaitCIOK(t, ctx, r.pool, head, last)
	testwait.Until(t, "no head to be noted", func() (string, bool) {
		noted := r.metricValue("envoy_dispatch_ci_intake_noted_heads")
		return noted, noted == "0"
	})
	var writes int
	if err := r.pool.QueryRow(ctx, `select count(*) from view_writes`).Scan(&writes); err != nil || writes != 1 {
		t.Errorf("the view was written %d times (%v), want once for the five batches", writes, err)
	}
	if waits, waited := r.viewWaits(); waits != 1 || waited < held.Seconds() {
		t.Errorf("%g waits of %g s are counted, want one of at least %v", waits, waited, held)
	}
	if waited := r.metricValue("envoy_dispatch_ci_intake_oldest_noted_head_seconds"); waited != "0" {
		t.Errorf("the oldest noted head has waited %s s with none noted, want 0", waited)
	}
}

// A webhook that stands still with the merge window's facts of #7 holds up no event of another commit. The
// write of #7's view waits for that row, and meanwhile the intake applies events of #8's head and of a
// commit that no pull request has. Once the row is free, both views are written.
// Mutant: the loop writes a view before its next batch (the events after #7's are never applied).
func TestAHeldPullRequestHoldsUpNoEventOfAnotherCommit(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, held, other := t.Context(), repairSHA(906), repairSHA(907)
	window := seedViewedPull(t, ctx, r.pool, held)
	seedWindowLanePull(t, ctx, r.pool, window.Repos, viewsRepo, 8, other, "ci-ok")
	webhook := beginHolding(t, ctx, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, windowFactsLock, viewsRepo, 7)
		return err
	})
	startWindowIntake(r, window)
	first := r.publish(ciOKStatus(t, held, "success", 0))
	awaitHeldViewWrite(t, ctx, webhook)
	var last uint64
	for i, commit := range []string{other, repairSHA(908), other} {
		last = r.publish(ciOKStatus(t, commit, "success", i+1))
		r.awaitApplied(last)
	}
	if err := webhook.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	awaitCIOK(t, ctx, r.pool, held, first)
	testwait.Until(t, "the view of #8 to hold ci-ok passed", func() (cievents.WindowChecks, bool) {
		view, written := windowViewRow(t, ctx, r.pool, viewsRepo, 8, other)
		return view, written && view.Passed["ci-ok"] != "" && view.Generation >= last
	})
}

func sevenAt(t *testing.T, ctx context.Context, pool *store.Pool, head string) mergewindow.PullRequest {
	t.Helper()
	s, err := windowAttributor().LoadWindowSnapshot(ctx, pool, viewsRepo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 && p.Head == head })
	if i < 0 {
		t.Fatalf("the snapshot holds no #7 at its head: %+v", s.PullRequests)
	}
	return s.PullRequests[i]
}

// The checks of a head whose view is behind its record read as unread, whichever way the record moved.
// A head passed ci-ok while its ci runs. While the worker cannot write, ci-ok fails, and then passes
// again: after each of them the snapshot has the checks unread and no success of ci-ok, and its ci still
// counts as running. It has the success again once the worker has written.
// Mutants: the snapshot takes a view of any age (it has the success of the ci-ok that failed); it takes
// nothing from a view that is behind (its ci no longer runs).
func TestAHeadWhoseViewIsBehindHasItsChecksUnreadAndItsCIRunning(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, head := t.Context(), repairSHA(902)
	window := seedViewedPull(t, ctx, r.pool, head)
	startWindowIntake(r, window)
	reads := func(when string, wantUnread, wantPassed bool) {
		t.Helper()
		pr := sevenAt(t, ctx, r.pool, head)
		unread, passed := slices.Contains(pr.Unread, mergewindow.UnreadChecks), slices.Contains(pr.SuccessfulChecks, "ci-ok")
		if running := mergewindow.WaitingOwnCI(pr).Name; unread != wantUnread || passed != wantPassed || running != "ci" {
			t.Errorf("%s: the checks of #7 are unread: %t, ci-ok passed: %t, and %q runs; want unread %t, passed %t and ci",
				when, unread, passed, running, wantUnread, wantPassed)
		}
	}
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: viewsRepo, id: 8101, sha: head, name: "ci", app: 15368, status: "in_progress"}, "ci-runs"))
	first := r.publish(ciOKStatus(t, head, "success", 0))
	awaitCIOK(t, ctx, r.pool, head, first)
	reads("ci-ok passed and its view is written", false, true)
	_, release := holdViewWrites(t, ctx, r.pool)
	r.awaitApplied(r.publish(ciOKStatus(t, head, "failure", 1)))
	reads("ci-ok failed and its view waits", true, false)
	again := r.publish(ciOKStatus(t, head, "success", 2))
	r.awaitApplied(again)
	reads("ci-ok passed again and its view waits", true, false)
	release()
	awaitCIOK(t, ctx, r.pool, head, again)
	reads("ci-ok passed again and its view is written", false, true)
}

// A head that was only noted when its process ended has its view from the next process, with no
// new event and no pass of the window. The process ends while its worker cannot write. The next
// one binds one of the three durables, a different one in each row, and that bind alone finds the
// head. Its checks read as unread until then, so the view is current at most a minute after the
// take-over. Mutants: the bind looks for no head whose view is behind (the view stays missing), and
// the bind looks after 61 s (the view comes too late).
func TestATakeOverFindsTheHeadsThatWereOnlyNoted(t *testing.T) {
	t.Parallel()
	for i, durable := range []string{envoybustest.DispatchCIDurable, cievidence.ReceiptsDurable, cievidence.NotificationsDurable} {
		t.Run(durable, func(t *testing.T) {
			t.Parallel()
			r := newDedicatedRepairRig(t)
			ctx, head := t.Context(), repairSHA(910+i)
			window := seedViewedPull(t, ctx, r.pool, head)
			_, release := holdViewWrites(t, ctx, r.pool)
			stop := r.startDedicatedWith(window, shortCIIntakeWaits)
			seq := r.publish(ciOKStatus(t, head, "success", 0))
			r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, seq)
			stop()
			release()
			if view, held := windowViewRow(t, ctx, r.pool, viewsRepo, 7, head); held {
				t.Fatalf("the process that ended wrote the view %+v, want the head only noted", view)
			}
			r.options.window = window
			taken := time.Now()
			r.startLane(durable)
			awaitCIOK(t, ctx, r.pool, head, seq)
			if took := time.Since(taken); took > time.Minute {
				t.Errorf("the view was current %s after the take-over, want at most %s", took, time.Minute)
			}
		})
	}
}

// A view that cannot be written keeps its head noted and is tried again, and it holds up no other
// head. The write of #7's view is refused at first, and #8's is not.
// Mutant: a head whose write failed is not noted any more (the view of #7 stays missing).
func TestAViewThatWasRefusedIsTriedAgain(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, refused, other := t.Context(), repairSHA(903), repairSHA(904)
	window := seedViewedPull(t, ctx, r.pool, refused)
	seedWindowLanePull(t, ctx, r.pool, window.Repos, viewsRepo, 8, other, "ci-ok")
	if _, err := r.pool.Exec(ctx, `alter table pull_request_event_window_checks add constraint refuse_seven check (number <> 7)`); err != nil {
		t.Fatal(err)
	}
	startWindowIntake(r, window)
	seq := r.publish(ciOKStatus(t, refused, "success", 0))
	testwait.Until(t, "the refused view to be counted", func() (string, bool) {
		failures := r.metricValue("envoy_dispatch_ci_intake_window_failures_total")
		return failures, failures != "" && failures != "0"
	})
	r.publish(ciOKStatus(t, other, "success", 0))
	testwait.Until(t, "the view of #8", func() (cievents.WindowChecks, bool) {
		return windowViewRow(t, ctx, r.pool, viewsRepo, 8, other)
	})
	if _, err := r.pool.Exec(ctx, `alter table pull_request_event_window_checks drop constraint refuse_seven`); err != nil {
		t.Fatal(err)
	}
	awaitCIOK(t, ctx, r.pool, refused, seq)
}

// A parked event that is replayed changes a head like any other, so its head gets its view.
// Mutant: the replay notes no head (the view of #7 stays missing).
func TestAReplayedEventGetsItsHeadItsView(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, head := t.Context(), repairSHA(905)
	window := seedViewedPull(t, ctx, r.pool, head)
	startWindowIntake(r, window)
	testwait.Eventually(t, "the bind to have looked for heads whose view is behind", func() bool {
		return len(r.logged("dispatch ci intake: noted the open heads whose merge window view is behind the record")) > 0
	})
	r.insertParked(contracts.GithubStatusKind, ciOKStatus(t, head, "success", 0), r.streamEpoch(), 1<<20, time.Now())
	awaitCIOK(t, ctx, r.pool, head, 0)
}
