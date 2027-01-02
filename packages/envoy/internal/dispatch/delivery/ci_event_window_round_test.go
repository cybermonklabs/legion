package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const insertsView = "insert into pull_request_event_window_checks"

var roundEnded = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func seedRound(t *testing.T, ctx context.Context, pool *store.Pool) (CIWindow, []cievents.HeadRef) {
	t.Helper()
	return seedHeads(t, ctx, pool, 3)
}

func seedHeads(t *testing.T, ctx context.Context, pool *store.Pool, count int) (CIWindow, []cievents.HeadRef) {
	t.Helper()
	window := CIWindow{Repos: []string{viewsRepo}}
	writer := cieventstest.New(t, pool)
	var heads []cievents.HeadRef
	for n := range count {
		number, head := 7+n, repairSHA(920+n)
		seedWindowLanePull(t, ctx, pool, window.Repos, viewsRepo, number, head, "ci-ok")
		writer.Head(cieventstest.Run{Repo: viewsRepo, SHA: head, Name: "ci-ok", ID: int64(1000 + number), SuiteID: int64(2000 + number),
			Conclusion: "success", CompletedAt: roundEnded})
		heads = append(heads, cievents.HeadRef{Repo: viewsRepo, SHA: head})
	}
	return window, heads
}

func recordRound(ctx context.Context, window CIWindow, pool *store.Pool, heads []cievents.HeadRef) []error {
	_, errs := window.recordHeads(ctx, pool, cievents.StoreReader{Queryer: pool}, heads)
	return errs
}

func wantViews(t *testing.T, ctx context.Context, pool *store.Pool, journaled int, want ...int) {
	t.Helper()
	var numbers []int
	var events int
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(number order by number), '{}'),
		(select count(*) from merge_window_events where kind = 'check_run') from pull_request_event_window_checks`).Scan(&numbers, &events); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(numbers, want) || events != journaled {
		t.Errorf("the views of %v and %d check runs in the journal are stored, want the views of %v and %d check runs", numbers, events, want, journaled)
	}
}

// The views of a round and the journal of their check runs are one transaction, so the round waits
// for the disk once.
// Mutant: each view commits by itself (four commits).
func TestARoundOfViewsCommitsOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	window, heads := seedRound(t, ctx, database.Pool)
	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)).Pool
	from := sent.RoundTripCount()
	for i, err := range recordRound(ctx, window, pool, heads) {
		if err != nil {
			t.Errorf("the view of %s: %v", heads[i].SHA, err)
		}
	}
	commits, views := 0, 0
	for _, trip := range sent.RoundTripsSince(from) {
		for _, statement := range trip.Statements {
			switch {
			case statement.SQL == "commit":
				commits++
			case strings.Contains(statement.SQL, insertsView):
				views++
			}
		}
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read the wire: %v", blind)
	}
	if commits != 2 || views != 3 {
		t.Errorf("a round of %d views took %d commits, want one for its reads and one for its writes", views, commits)
	}
	wantViews(t, ctx, pool, 3, 7, 8, 9)
}

// A view that is refused takes no other view of its round with it, whether its row is refused or
// the trigger of its cause, which waits for the commit unless the round runs it before.
// Mutants: the views have no savepoint (no view is stored); the trigger waits for the commit (no view is stored).
func TestARefusedViewTakesNoOtherViewOfItsRound(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]string{
		"its row": `alter table pull_request_event_window_checks add constraint refuse_eight check (number <> 8)`,
		"the trigger of its cause": `create or replace function pull_request_event_window_checks_cause() returns trigger language plpgsql as $$
			begin if new.number = 8 then raise exception 'refuse_eight'; end if; return null; end $$`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := storetest.Open(t).Pool, t.Context()
			window, heads := seedRound(t, ctx, pool)
			if _, err := pool.Exec(ctx, refuse); err != nil {
				t.Fatal(err)
			}
			for i, err := range recordRound(ctx, window, pool, heads) {
				if refused := i == 1; (err != nil) != refused || refused && !strings.Contains(err.Error(), "refuse_eight") {
					t.Errorf("the view of #%d: %v, want it refused: %t", 7+i, err, refused)
				}
			}
			wantViews(t, ctx, pool, 3, 7, 9)
		})
	}
}

// A view that is taken back stays noted, alone of its round, and a later round writes it.
// Mutant: a view that is taken back leaves no error (its head is forgotten).
func TestAViewThatIsTakenBackComesInALaterRound(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedRound(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table pull_request_event_window_checks add constraint refuse_eight check (number <> 8)`); err != nil {
		t.Fatal(err)
	}
	views := newWindowViews(window, pool, slog.New(slog.DiscardHandler), metrics.New())
	views.note(heads, time.Now())
	running, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); views.run(running) }()
	defer func() { stop(); testwait.Receive(t, "the worker of the views to stop", ended) }()
	noted := func(want int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d heads to be noted", want), func() (int64, bool) { return views.count(), views.count() == want })
	}
	noted(1)
	wantViews(t, ctx, pool, 3, 7, 9)
	if _, err := pool.Exec(ctx, `alter table pull_request_event_window_checks drop constraint refuse_eight`); err != nil {
		t.Fatal(err)
	}
	noted(0)
	wantViews(t, ctx, pool, 3, 7, 8, 9)
}

// An event that comes between the read and the write of each round keeps a head's view away, so the
// worker reads a head alone once it was refused and has waited for windowViewsAloneAfter.
// Mutant: no head is read alone (the busy head has no view at the end).
func TestAHeadThatEachRoundRefusesIsReadAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedRound(t, ctx, pool)
	busy, others := heads[0], heads[1:]
	writer := cieventstest.New(t, pool)
	var views *windowViews
	var since time.Time
	var rounds, lateRounds, viewedBetween atomic.Int64
	waits := func() (busyWaits bool, together int) {
		views.mu.Lock()
		defer views.mu.Unlock()
		for _, head := range views.noted {
			if head.writing {
				together++
			}
		}
		return views.noted[busy] != nil, together
	}
	const viewed = `select coalesce(array_agg(number order by number), '{}') from pull_request_event_window_checks
		where ci_window_evidence_current(repo, head_sha, settlement)`
	setViewsRead(t, &window, func() {
		if busyWaits, together := waits(); busyWaits && together > 1 {
			round := rounds.Add(1)
			if time.Since(since) > windowViewsAloneAfter {
				lateRounds.Add(1)
			}
			var numbers []int
			if err := pool.QueryRow(ctx, viewed).Scan(&numbers); err != nil {
				t.Error(err)
			}
			if slices.Equal(numbers, []int{8, 9}) {
				viewedBetween.Add(1)
			}
			writer.Head(cieventstest.Run{Repo: viewsRepo, SHA: busy.SHA, Name: "ci-ok", ID: 1007, SuiteID: 2007,
				Conclusion: "success", CompletedAt: roundEnded.Add(time.Duration(round) * time.Second)})
			views.note(others, time.Now())
		}
	})
	views = newWindowViews(window, pool, slog.New(slog.DiscardHandler), metrics.New())
	since = time.Now()
	views.note(heads, since)
	running, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); views.run(running) }()
	defer func() { stop(); testwait.Receive(t, "the worker of the views to stop", ended) }()
	testwait.Until(t, "the busy head to get its view, or ten rounds after it may be read alone", func() (int64, bool) {
		busyWaits, _ := waits()
		return lateRounds.Load(), !busyWaits || lateRounds.Load() >= 10
	})
	var numbers []int
	if err := pool.QueryRow(ctx, viewed).Scan(&numbers); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(numbers, []int{7, 8, 9}) {
		t.Errorf("after %d rounds that refused #7, the views of %v are stored, want those of #7, #8 and #9", rounds.Load(), numbers)
	}
	if late := lateRounds.Load(); late > 1 {
		t.Errorf("%d rounds came after #7 had waited %v, want at most one before it is read alone", late, windowViewsAloneAfter)
	}
	if rounds.Load() < 3 || viewedBetween.Load() < rounds.Load()-1 {
		t.Errorf("#8 and #9 alone had their views in %d of the %d rounds that refused #7, want it in each but the first", viewedBetween.Load(), rounds.Load())
	}
}

// A head whose CI has ended needs only its last view to merge, and one that still changes cannot merge
// yet. So with as many changing heads as a round takes, all noted before a quiet one, the quiet one has
// its view from the next round.
// Mutant: a round takes its heads by their age alone (the quiet head has no view after the second round).
func TestAQuietHeadIsViewedBeforeTheHeadsThatStillChange(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedHeads(t, ctx, pool, windowViewsAtOnce+1)
	busy, quiet := heads[:windowViewsAtOnce], heads[windowViewsAtOnce:]
	writer, rounds := cieventstest.New(t, pool), 0
	setViewsRead(t, &window, func() {
		rounds++
		for n, head := range busy {
			writer.Head(cieventstest.Run{Repo: viewsRepo, SHA: head.SHA, Name: "ci-ok", ID: int64(1007 + n), SuiteID: int64(2007 + n),
				Conclusion: "success", CompletedAt: roundEnded.Add(time.Duration(rounds) * time.Second)})
		}
	})
	views, noted := newWindowViews(window, pool, slog.New(slog.DiscardHandler), metrics.New()), time.Now()
	views.note(busy, noted)
	views.note(quiet, noted.Add(time.Millisecond))
	for _, want := range [][]int{{}, {7 + windowViewsAtOnce}} {
		taken, _ := views.takeRound(time.Now())
		views.record(ctx, taken)
		var numbers []int
		if err := pool.QueryRow(ctx, `select coalesce(array_agg(number order by number), '{}') from pull_request_event_window_checks`).Scan(&numbers); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(numbers, want) {
			t.Errorf("after round %d of %d heads the views of %v are stored, want those of %v", rounds, len(taken), numbers, want)
		}
	}
	if waiting := views.count(); waiting != windowViewsAtOnce {
		t.Errorf("%d heads are still noted, want the %d that changed in each round", waiting, windowViewsAtOnce)
	}
}

// Only the oldest head that a round refused is read alone, and none that is young, not refused or put off.
// Mutant: the age is not read (the young head is taken).
func TestOneRefusedHeadIsReadAloneAfterARound(t *testing.T) {
	t.Parallel()
	views, now := newWindowViews(CIWindow{}, nil, slog.New(slog.DiscardHandler), metrics.New()), time.Now()
	ref := func(sha string) cievents.HeadRef { return cievents.HeadRef{Repo: viewsRepo, SHA: sha} }
	old := now.Add(-2 * windowViewsAloneAfter)
	views.noted = map[cievents.HeadRef]*notedHead{
		ref("put off"):     {since: old.Add(-2 * time.Second), refused: true, after: now.Add(time.Second)},
		ref("not refused"): {since: old.Add(-time.Second)},
		ref("oldest"):      {since: old, refused: true},
		ref("second"):      {since: old.Add(time.Millisecond), refused: true},
	}
	young := map[cievents.HeadRef]*notedHead{ref("young"): {since: now.Add(-windowViewsAloneAfter), refused: true}}
	if heads := views.takeRefused(now); !slices.Equal(heads, []cievents.HeadRef{ref("oldest")}) {
		t.Errorf("%v is read alone, want the oldest refused head", heads)
	}
	views.noted = young
	if heads := views.takeRefused(now); len(heads) != 0 {
		t.Errorf("%v is read alone after %v, want none", heads, windowViewsAloneAfter)
	}
}

// A round that does not commit stores no view and leaves an error for each head, so each stays noted.
// Mutant: the round forgets the error of its commit (no head has an error).
func TestARoundThatDoesNotCommitLeavesEachHeadNoted(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedRound(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		create function refuse_commit() returns trigger language plpgsql as $$ begin raise exception 'refuse_commit'; end $$;
		create constraint trigger refuse_commit after insert on pull_request_event_window_checks deferrable initially deferred
			for each row when (new.number = 8) execute function refuse_commit()`); err != nil {
		t.Fatal(err)
	}
	for i, err := range recordRound(ctx, window, pool, heads) {
		if err == nil || !strings.Contains(err.Error(), "refuse_commit") {
			t.Errorf("the view of #%d: %v, want the commit's error", 7+i, err)
		}
	}
	wantViews(t, ctx, pool, 0)
}

// One of the window's own writes holds the facts of #8, which a round needs next, and then asks for those
// of #7, which the round holds. The round gives way before PostgreSQL sees a deadlock, and both end with
// all that they wrote: the views before the locked one, that one and those after it.
// Mutants: a later view waits for its lock as long as it takes (the round is ended as a deadlock); a round
// that gives way does not commit (#7 is not stored), or goes on after the locked view (#8 is not stored).
func TestARoundGivesWayToTheWindowsOwnWrites(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedRound(t, ctx, pool)
	own := beginHolding(t, ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, windowFactsLock, viewsRepo, 8)
		return err
	})
	round := make(chan error, 1)
	go func() { round <- errors.Join(recordRound(ctx, window, pool, heads)...) }()
	awaitHeldViewWrite(t, ctx, own)
	endOwnWrite(t, ctx, own, round)
	wantViews(t, ctx, pool, 3, 7, 8, 9)
}

func beginHolding(t *testing.T, ctx context.Context, pool *store.Pool, hold func(pgx.Tx) error) pgx.Tx {
	t.Helper()
	own, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rollbackOnItsOwnContext(ctx, own) })
	if err := hold(own); err != nil {
		t.Fatal(err)
	}
	return own
}

func endOwnWrite(t *testing.T, ctx context.Context, own pgx.Tx, round <-chan error) {
	t.Helper()
	if _, err := own.Exec(ctx, windowFactsLock, viewsRepo, 7); err != nil {
		t.Fatalf("the window's own write: %v", err)
	}
	if err := own.Commit(ctx); err != nil {
		t.Fatalf("the window's own commit: %v", err)
	}
	if err := testwait.Receive(t, "the round to end", round); err != nil {
		t.Errorf("the round: %v", err)
	}
}

// PostgreSQL looks for a deadlock from the side of every write that has waited for deadlock_timeout. One of
// the window's own writes waits for the facts of #7, which the round holds, and holds what the round needs
// next. So the round must not wait for it at that moment, and the window's own write ends well.
//
// The trigger holds the round back: with the facts of #7 until the own write has waited for them for the
// first share of deadlock_timeout, and before the facts of #8 for the second share.
// Mutants: a round does not look at its age (its first transaction tries a second view); it also waits a
// quarter of deadlock_timeout for a lock (the own write is ended as a deadlock); the journal waits for its
// lock as long as it takes (the same).
func TestTheWindowsOwnWriteIsNotEndedAsADeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		heads        int
		hold         func(ctx context.Context, tx pgx.Tx, heads []cievents.HeadRef) error
		seven, eight float64
	}{
		{"an old round needs the facts of its next view", 3, func(ctx context.Context, tx pgx.Tx, _ []cievents.HeadRef) error {
			_, err := tx.Exec(ctx, windowFactsLock, viewsRepo, 8)
			return err
		}, 0.6, 0.85},
		{"a young round needs a row of the journal", 1, func(ctx context.Context, tx pgx.Tx, heads []cievents.HeadRef) error {
			ended := roundEnded
			return writeWindowEvent(ctx, tx, viewsRepo, windowEvent{number: 7, head: heads[0].SHA, kind: "check_run", id: "1007", at: &ended})
		}, 0.2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			window, heads := seedRound(t, ctx, database.Pool)
			heads = heads[:tc.heads]
			if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
				create or replace function pull_request_event_window_checks_cause() returns trigger language plpgsql as $$
				declare
					share float := case new.number when 7 then %g when 8 then %g else 0 end;
					waited interval;
				begin
					if new.number = 7 then
						perform from pull_request_window_facts where repo = new.repo and number = new.number for update;
					end if;
					loop
						select max(clock_timestamp() - waitstart) into waited from pg_locks
						where not granted and pg_backend_pid() = any(pg_blocking_pids(pid));
						exit when coalesce(waited > share * current_setting('deadlock_timeout')::interval, new.number > 7);
						perform pg_sleep(0.005);
					end loop;
					perform from pull_request_window_facts where repo = new.repo and number = new.number for update;
					return null;
				end $$`, tc.seven, tc.eight)); err != nil {
				t.Fatal(err)
			}
			own := beginHolding(t, ctx, database.Pool, func(tx pgx.Tx) error { return tc.hold(ctx, tx, heads) })
			sent := &storetest.SentStatements{}
			pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)).Pool
			from := sent.RoundTripCount()
			round := make(chan error, 1)
			go func() { round <- errors.Join(recordRound(ctx, window, pool, heads)...) }()
			testwait.Until(t, "the round to hold the facts of #7", func() (int64, bool) {
				free, err := database.Pool.Exec(ctx, windowFactsLock+` skip locked`, viewsRepo, 7)
				if err != nil {
					t.Fatal(err)
				}
				return free.RowsAffected(), free.RowsAffected() == 0
			})
			endOwnWrite(t, ctx, own, round)
			wantViews(t, ctx, pool, tc.heads, []int{7, 8, 9}[:tc.heads]...)
			var tried []int
			views := 0
			for _, trip := range sent.RoundTripsSince(from) {
				for _, statement := range trip.Statements {
					switch {
					case strings.Contains(statement.SQL, insertsView):
						views++
					case statement.SQL == "commit":
						tried, views = append(tried, views), 0
					}
				}
			}
			if blind := sent.Blind(); len(blind) != 0 {
				t.Fatalf("the recorder could not read the wire: %v", blind)
			}
			if len(tried) < 2 || tried[1] != 1 {
				t.Errorf("the transactions of the round try %v views, want the second, its first that writes, to try one", tried)
			}
		})
	}
}

// A head has no view while one of its receipts has no copy, and the copy that covers the receipt notes
// the head again, also a marker of a job, which names no head itself. The refused write is no end of the
// head's wait.
// Mutants: the marker's result names no head (no head is noted after it); a refused write is counted as
// the view's (a wait is counted before the view).
func TestTheMarkerThatCoversAReceiptBringsTheViewOfItsHead(t *testing.T) {
	t.Parallel()
	pool, ctx := storetest.Open(t).Pool, t.Context()
	window, heads := seedHeads(t, ctx, pool, 1)
	marker := contracts.GithubCIMarkerEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: "job-marker",
		Body: map[string]any{"action": "completed", "repository": map[string]any{"id": windowLaneRepoIDs[viewsRepo], "full_name": viewsRepo}}},
		2_000_000, "past the hub's max payload of 1048576 bytes")
	marker.Topic = contracts.GitHubCICopyReferenceStreamSubject(contracts.GithubCICopySubject("acme", "widgets", contracts.GithubWorkflowJob, "completed"))
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		values ($1, $2, $3, 'workflow_job', 77, '', 0, 'job-marker', 1, 1, now(), 1, $4)`,
		viewsRepo, windowLaneRepoIDs[viewsRepo], heads[0].SHA, cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	met := metrics.New()
	views := newWindowViews(window, pool, slog.New(slog.DiscardHandler), met)
	writes := func(when string, wantEnded bool, want ...int) {
		t.Helper()
		taken, _ := views.takeRound(time.Now())
		views.record(ctx, taken)
		wantViews(t, ctx, pool, 1, want...)
		const waits = "envoy_dispatch_ci_intake_view_wait_seconds"
		if ended := strings.Contains(string(met.Text(waits)), waits+"_count 1\n"); ended != wantEnded {
			t.Errorf("%s: the head's wait is counted as ended: %t, want %t", when, ended, wantEnded)
		}
		if noted := views.count(); noted != 0 {
			t.Errorf("%s: %d heads are noted, want none", when, noted)
		}
	}
	views.note(heads, time.Now())
	writes("before the marker", false)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		results, _, err := cievents.ApplyBatch(ctx, pool, tx, cievents.Default(), []cievents.Raw{{Stream: cievidence.CopiesStream,
			Subject: marker.Topic, Data: data, StreamEpoch: 1, StreamSeq: 2, PublishedAt: time.Now()}})
		if err == nil {
			views.noteChanged(results[0].Applied)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writes("after the marker", true, 7)
}
