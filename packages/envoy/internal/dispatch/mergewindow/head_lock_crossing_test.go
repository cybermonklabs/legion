package mergewindow_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crossingRepo = "o/r"

func crossingStore(t *testing.T, database *store.Store, deadlockTimeout string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = deadlockTimeout
	})
}

func acquire(t *testing.T, database *store.Store) *pgxpool.Conn {
	t.Helper()
	lease, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire the pass's connection: %v", err)
	}
	t.Cleanup(lease.Release)
	return lease
}

func crossingHead(head string, at time.Time) delivery.PullRequestHead {
	return delivery.PullRequestHead{Repo: crossingRepo, Number: 1, HeadSHA: head, HeadRef: "work", BaseRef: "main",
		State: "open", AttributionSource: "none", Title: "the work", URL: "https://github.com/o/r/pull/1", EventAt: &at, CheckedAt: &at}
}

func journalEvent(t *testing.T, database *store.Store, number int, head string, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `insert into merge_window_events (repo, number, head, kind, source, event_at)
		values ($1, $2, $3, 'push', 'github', $4) returning id`, crossingRepo, number, head, at).Scan(&id); err != nil {
		t.Fatalf("journal the push of #%d: %v", number, err)
	}
	return id
}

func holdRow(t *testing.T, database *store.Store, query string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the row's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	tag, err := holder.Exec(t.Context(), query+` for update`, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold one row by %s: %d rows, %v", query, tag.RowsAffected(), err)
	}
	return holder
}

func eventLocked(t *testing.T, database *store.Store, id int64) bool {
	t.Helper()
	probe, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	_, err = probe.Exec(t.Context(), `select 1 from merge_window_events where id = $1 for no key update nowait`, id)
	if err != nil && !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("probe event %d: %v", id, err)
	}
	return err != nil
}

func requireCrossed(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		t.Errorf("%s deadlocked (SQLSTATE %s): %v", what, pgerrcode.DeadlockDetected, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

func TestADecisionAndAPushDoNotDeadlock(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	before := time.Unix(1_700_000_000, 0).UTC()
	now := before.Add(time.Second)
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, crossingHead("B", before)); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	pass := acquire(t, crossingStore(t, database, "100ms"))
	if err := mergewindow.DecideFree(ctx, pass, crossingRepo, 1, "A", before); err != nil {
		t.Fatalf("seed the decision: %v", err)
	}
	stale, other := journalEvent(t, database, 1, "A", now), journalEvent(t, database, 2, "Z", now)
	ids, err := mergewindow.UndecidedEvents(ctx, pass, crossingRepo)
	if err != nil || !slices.Equal(ids, []int64{stale, other}) {
		t.Fatalf("undecided events = %v, %v, want %d and %d", ids, err, stale, other)
	}

	holder := holdRow(t, database, `select 1 from merge_window_events where id = $1`, other)
	decided := make(chan error, 1)
	go func() {
		decided <- mergewindow.DecideUnread(ctx, pass, crossingRepo, 1, "B", now.Add(mergewindow.GitHubReadBound), ids, now)
	}()
	passPID := pass.Conn().PgConn().PID()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, passPID, decided); ended {
		t.Fatalf("the decision ended (%v) while #2's event was held", err)
	}
	if !eventLocked(t, database, stale) {
		t.Fatal("the decision reached #2's event before #1's, so this schedule shows nothing")
	}
	pushes := crossingStore(t, database, "1h")
	var pushPID uint32
	if err := pushes.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pushPID); err != nil {
		t.Fatalf("read the push's backend: %v", err)
	}
	pushed := make(chan error, 1)
	go func() {
		head := crossingHead("C", now)
		head.Before, head.FromEvent = "B", true
		pushed <- delivery.UpsertPullRequestHead(ctx, pushes.Pool, nil, head)
	}()
	pushErr, ended := storetest.WaitForQueuedBehindBackend(t, database, passPID, pushPID, pushed)
	t.Logf("the push queued behind the decision: %t", !ended)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release #2's event: %v", err)
	}
	decideErr := testwait.Receive(t, "the decision to end", decided)
	if !ended {
		pushErr = testwait.Receive(t, "the push to end", pushed)
	}
	requireCrossed(t, "the decision", decideErr)
	requireCrossed(t, "the push", pushErr)
	if decideErr != nil || pushErr != nil {
		t.FailNow()
	}

	var head string
	var undecided, peerReads int
	if err := database.Pool.QueryRow(ctx, `select
			(select head_sha from pull_request_heads where repo = $1 and number = 1),
			(select count(*) from merge_window_events where repo = $1 and decided_at is null),
			(select count(*) from merge_window_events where repo = $1 and number = 1 and head = 'B' and kind = 'peer_read_decision' and verdict = 'unread')`,
		crossingRepo).Scan(&head, &undecided, &peerReads); err != nil {
		t.Fatalf("read what the crossing committed: %v", err)
	}
	if head != "C" || undecided != 0 || peerReads != 1 {
		t.Errorf("the head is at %q with %d undecided events and %d peer read decisions, want C, none and one", head, undecided, peerReads)
	}
}

func TestAFillTakesItsEventsInIDOrder(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	now := time.Unix(1_700_000_000, 0).UTC()
	pass := acquire(t, crossingStore(t, database, "1s"))
	first, middle, last := journalEvent(t, database, 1, "A", now), journalEvent(t, database, 2, "B", now), journalEvent(t, database, 3, "C", now)
	if _, err := database.Pool.Exec(ctx, `update merge_window_events set source_id = 'moved' where id = $1`, first); err != nil {
		t.Fatalf("store the first event after the others: %v", err)
	}
	for _, setting := range []string{"enable_indexscan", "enable_indexonlyscan", "enable_bitmapscan"} {
		if _, err := pass.Exec(ctx, `select set_config($1, 'off', false)`, setting); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}

	holder := holdRow(t, database, `select 1 from merge_window_events where id = $1`, middle)
	filled := make(chan error, 1)
	go func() {
		filled <- mergewindow.FillDecided(ctx, pass, crossingRepo, []int64{first, middle, last}, now)
	}()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, pass.Conn().PgConn().PID(), filled); ended {
		t.Fatalf("the fill ended (%v) while the middle event was held", err)
	}
	if !eventLocked(t, database, first) || eventLocked(t, database, last) {
		t.Errorf("waiting at the middle event, the fill holds the first %t and the last %t, want the first alone: the events are not taken in id order",
			eventLocked(t, database, first), eventLocked(t, database, last))
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the middle event: %v", err)
	}
	if err := testwait.Receive(t, "the fill to end", filled); err != nil {
		t.Fatalf("fill the events: %v", err)
	}
	var undecided int
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_window_events where repo = $1 and decided_at is null`, crossingRepo).Scan(&undecided); err != nil || undecided != 0 {
		t.Errorf("%d events are undecided after the fill (%v), want none", undecided, err)
	}
}

func TestAJournalRowAnotherWriterHoldsIsLeftForALaterPrune(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, journal := range []struct{ table, held, seed string }{
		{"merge_window_events", "number = 1", `insert into merge_window_events (repo, number, head, kind, source, event_at)
			select 'o/r', n, 'h', 'push', 'github', $1 from generate_series(1, 2) n`},
		{"merge_window_dispatch_changes", "number = 1", `insert into merge_window_dispatch_changes (repo, number, kind, source_id, changed_at)
			select 'o/r', n, 'result', n::text, $1 from generate_series(1, 2) n`},
		{"merge_window_label_writes", "number = 1", `insert into merge_window_label_writes (repo, number, head, action, written_at, outcome)
			select 'o/r', n, 'h', 'add', $1, 'failed' from generate_series(1, 2) n`},
	} {
		t.Run(journal.table, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			now := time.Now()
			if _, err := database.Pool.Exec(ctx, journal.seed, now.Add(-60*24*time.Hour)); err != nil {
				t.Fatalf("seed %s: %v", journal.table, err)
			}
			remaining := func() int {
				t.Helper()
				var rows int
				if err := database.Pool.QueryRow(ctx, `select count(*) from `+journal.table).Scan(&rows); err != nil {
					t.Fatalf("count the rows of %s: %v", journal.table, err)
				}
				return rows
			}
			holder := holdRow(t, database, `select 1 from `+journal.table+` where `+journal.held)
			one := storetest.SingleConnection(t, database)
			var pid uint32
			if err := one.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the prune's backend: %v", err)
			}
			pruned := make(chan error, 1)
			go func() { pruned <- mergewindow.PruneJournal(ctx, one.Pool, now) }()
			err, ended := storetest.WaitForQueuedBehind(t, holder, pid, pruned)
			if !ended {
				if err := holder.Rollback(ctx); err != nil {
					t.Fatalf("release the held row: %v", err)
				}
				if err := testwait.Receive(t, "the prune to end once the row was released", pruned); err != nil {
					t.Fatalf("prune the journal: %v", err)
				}
				t.Fatalf("the prune of %s waited on a row another transaction holds, want it left for a later prune", journal.table)
			}
			if err != nil {
				t.Fatalf("prune the journal beside a held row: %v", err)
			}
			if rows := remaining(); rows != 1 {
				t.Fatalf("%s holds %d rows after the prune, want the held one alone", journal.table, rows)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the held row: %v", err)
			}
			if err := mergewindow.PruneJournal(ctx, database.Pool, now); err != nil {
				t.Fatalf("prune the journal again: %v", err)
			}
			if rows := remaining(); rows != 0 {
				t.Fatalf("%s holds %d rows after the later prune, want none", journal.table, rows)
			}
		})
	}
}

func TestADecisionTakesEveryReferencedHeadBeforeItsEvents(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, tc := range []struct {
		name   string
		number int
		fill   bool
	}{
		{"a new decision without an input event", 1, false},
		{"an event for a different current head", 2, false},
		{"a removed decision without an input event", 3, false},
		{"an unchanged input with an old-head event", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			before := time.Unix(1_700_000_000, 0).UTC()
			now := before.Add(time.Second)
			for number := 1; number <= 3; number++ {
				head := crossingHead("current", before)
				head.Number = number
				if number == 2 {
					head.Repo = "O/R"
				}
				if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, head); err != nil {
					t.Fatalf("seed #%d's head: %v", number, err)
				}
			}
			pass := acquire(t, crossingStore(t, database, "1s"))
			if err := mergewindow.DecideFree(ctx, pass, crossingRepo, 3, "former", before); err != nil {
				t.Fatalf("seed the decision to remove: %v", err)
			}
			id := journalEvent(t, database, 2, "former", now)
			holder := holdRow(t, database, `select 1 from pull_request_heads where lower(repo) = $1 and number = $2`,
				crossingRepo, tc.number)
			decided := make(chan error, 1)
			go func() {
				if tc.fill {
					decided <- mergewindow.FillDecided(ctx, pass, crossingRepo, []int64{id}, now)
					return
				}
				decided <- mergewindow.DecideUnread(ctx, pass, crossingRepo, 1, "current",
					now.Add(mergewindow.GitHubReadBound), []int64{id}, now)
			}()
			if err, ended := storetest.WaitForQueuedBehind(t, holder, pass.Conn().PgConn().PID(), decided); ended {
				t.Fatalf("the decision ended (%v) while a referenced head was held", err)
			}
			if eventLocked(t, database, id) {
				t.Error("the decision took its event before all its referenced heads")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the referenced head: %v", err)
			}
			if err := testwait.Receive(t, "the decision to end", decided); err != nil {
				t.Fatalf("decide the journal after the head is released: %v", err)
			}
			var verdict string
			var changed bool
			var decidedAt *time.Time
			if err := database.Pool.QueryRow(ctx, `select verdict, changed, decided_at from merge_window_events where id = $1`,
				id).Scan(&verdict, &changed, &decidedAt); err != nil {
				t.Fatalf("read the old-head event: %v", err)
			}
			if verdict != "" || changed || decidedAt == nil || !decidedAt.Equal(now) {
				t.Errorf("the old-head event has verdict %q, changed %t and decided_at %v, want blank, false and %v",
					verdict, changed, decidedAt, now)
			}
			wantNumber, wantPeerReads := 1, 1
			if tc.fill {
				wantNumber, wantPeerReads = 3, 0
			}
			var numbers []int
			var peerReads int
			if err := database.Pool.QueryRow(ctx, `select
					(select array_agg(number order by number) from merge_window_decisions where repo = $1),
					(select count(*) from merge_window_events where repo = $1 and number = 1 and head = 'current'
						and kind = 'peer_read_decision' and verdict = 'unread' and changed and decided_at = $2)`,
				crossingRepo, now).Scan(&numbers, &peerReads); err != nil {
				t.Fatalf("read the decisions after the head is released: %v", err)
			}
			if !slices.Equal(numbers, []int{wantNumber}) || peerReads != wantPeerReads {
				t.Errorf("decisions cover %v with %d peer-read events, want [%d] and %d",
					numbers, peerReads, wantNumber, wantPeerReads)
			}
		})
	}
}
