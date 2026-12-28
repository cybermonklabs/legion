package lockstep

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const Wait = 30 * time.Second

const (
	StepOwner      = "the owner's lock"
	StepFence      = "the revision fence's document_block_versions row"
	StepHeld       = "the projection rows, read again under the fence"
	StepNode       = "the node rows"
	StepTuple      = "the tuple append"
	StepProjection = "the projection rows"
	StepEvent      = "the project of the event"
)

var fencedSteps = []string{StepHeld, StepNode, StepTuple, StepProjection}

type Hold struct {
	Name, Step string
	Taken      bool
	Kind, ID   string
	Names      *Hold
	Statement  string
	// Unlocked are the tables that the run may hold no lock on while it waits here.
	Unlocked []string
	// Unwritten are the tables that the run may not have written while it waits here. It can hold a share lock on their
	// rows: a write of the store first locks the rows that its keys come from.
	Unwritten []string
	Tx        pgx.Tx

	released bool
}

func Begin(t testing.TB, database *store.Store, hold *Hold) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction holding %s: %v", hold.Name, err)
	}
	hold.Tx = tx
	testcleanup.Add(t, hold.Release)
}

func (h *Hold) Release() {
	if h.released {
		return
	}
	h.released = true
	_ = h.Tx.Rollback(context.Background())
}

func (h *Hold) Released() bool { return h.released }

func HoldRow(t testing.TB, database *store.Store, hold *Hold, statement string, args ...any) *Hold {
	t.Helper()
	Begin(t, database, hold)
	tag, err := hold.Tx.Exec(context.Background(), statement, args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %d rows, %v", hold.Name, tag.RowsAffected(), err)
	}
	return hold
}

var OwnerLockStatement = strings.ToLower(store.OwnerLockStatement)

func HoldOwner(t testing.TB, database *store.Store, hold *Hold, owner store.Owner) *Hold {
	t.Helper()
	Begin(t, database, hold)
	if err := store.LockOwner(context.Background(), hold.Tx, owner); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

func RequireStoppedAt(t testing.TB, ctx context.Context, database *store.Store, pid uint32, run string, hold *Hold) {
	t.Helper()
	running := strings.ToLower(WaitingStatement(t, database, pid))
	locked := TablesLockedBy(t, ctx, database, pid)
	shown := running
	if len(shown) > 120 {
		shown = shown[:120] + "..."
	}
	t.Logf("%s waits behind %s (%s) at %q, holding locks on %v", run, hold.Name, hold.Step, shown, locked)
	if hold.Statement != "" && !strings.HasPrefix(running, hold.Statement) {
		t.Errorf("%s waits behind %s (%s) at %q, which is not the statement that takes that step (it starts %q)",
			run, hold.Name, hold.Step, shown, hold.Statement)
	}
	for _, table := range hold.Unlocked {
		if slices.Contains(locked, table) {
			t.Errorf("%s already holds a lock on %s while it waits behind %s (%s): it ran a statement on %s, a table of a later step or of a step it does not take, before it took %s (it holds locks on %v)",
				run, table, hold.Name, hold.Step, table, hold.Step, locked)
		}
	}
	if len(hold.Unwritten) == 0 {
		return
	}
	written := TablesWrittenBy(t, ctx, database, pid)
	for _, table := range hold.Unwritten {
		if slices.Contains(written, table) {
			t.Errorf("%s has already written %s while it waits behind %s (%s): it wrote %s, a table of a later step or of a step it does not take, before it took %s (it has written %v)",
				run, table, hold.Name, hold.Step, table, hold.Step, written)
		}
	}
}

func RequireTheStoreLockOrder(t testing.TB, run string, holds, queued []*Hold) {
	t.Helper()
	order := HoldNames(queued)
	t.Logf("%s queued behind, in order: %s", run, order)
	at := func(hold *Hold) int { return slices.Index(queued, hold) }
	for _, hold := range holds {
		position := at(hold)
		switch {
		case !hold.Taken && position >= 0:
			t.Errorf("%s queued behind %s (%s), a step it does not take, after %s: it took %s after a step it had already taken, out of the store's lock order (queued in order: %s)",
				run, hold.Name, hold.Step, HoldNames(queued[:position]), hold.Step, order)
		case hold.Taken && position < 0:
			t.Errorf("%s never queued behind %s (%s) (queued in order: %s): the step was not taken while its row was held",
				run, hold.Name, hold.Step, order)
		}
	}
	before := func(earlier, later *Hold, rule string) {
		t.Helper()
		first, second := at(earlier), at(later)
		if second >= 0 && (first < 0 || first > second) {
			t.Errorf("%s took %s (%s) before %s (%s): %s (queued in order: %s)",
				run, later.Name, later.Step, earlier.Name, earlier.Step, rule, order)
		}
	}
	for _, hold := range holds {
		if !hold.Taken {
			continue
		}
		for _, other := range holds {
			if !other.Taken || other.Step == hold.Step {
				continue
			}
			switch {
			case hold.Step == StepOwner:
				before(hold, other, "the owner's lock comes first")
			case hold.Step == StepFence && slices.Contains(fencedSteps, other.Step):
				before(hold, other, "the revision fence's row comes before the rows it guards")
			case other.Step == StepEvent:
				before(hold, other, "the project of the event comes last")
			}
		}
		if hold.Names != nil && hold.Names.Taken {
			before(hold.Names, hold, "a node's row comes before the projection row whose foreign key names it")
		}
	}
	for _, ascending := range []struct{ step, rule string }{
		{StepOwner, "several owners' locks are taken in ascending owner key"},
		{StepFence, "several documents' fence rows are taken in document id order"},
		{StepNode, "several node rows are taken in ascending (kind, id)"},
	} {
		var previous *Hold
		for _, hold := range queued {
			if !hold.Taken || hold.Step != ascending.step {
				continue
			}
			if previous != nil && (hold.Kind < previous.Kind || hold.Kind == previous.Kind && hold.ID < previous.ID) {
				t.Errorf("%s took %s before %s: %s, so %s %s before %s %s (queued in order: %s)",
					run, previous.Name, hold.Name, ascending.rule, hold.Kind, hold.ID, previous.Kind, previous.ID, order)
			}
			previous = hold
		}
	}
}

func HoldNames(holds []*Hold) string {
	names := make([]string, len(holds))
	for index, hold := range holds {
		names[index] = hold.Name
	}
	return "[" + strings.Join(names, ", ") + "]"
}

func TablesLockedBy(t testing.TB, ctx context.Context, database *store.Store, pid uint32) []string {
	t.Helper()
	return tablesOf(t, ctx, database, pid, "true")
}

// TablesWrittenBy are the tables on which backend pid holds a stronger lock than a read or a row lock takes.
func TablesWrittenBy(t testing.TB, ctx context.Context, database *store.Store, pid uint32) []string {
	t.Helper()
	return tablesOf(t, ctx, database, pid, "l.granted and l.mode not in ('AccessShareLock', 'RowShareLock')")
}

func tablesOf(t testing.TB, ctx context.Context, database *store.Store, pid uint32, lock string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select distinct c.relname::text from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and c.relkind in ('r', 'p') and `+lock+`
		order by 1`, pid)
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables backend %d has locked: %v", pid, err)
	}
	return tables
}

func WaitingStatement(t testing.TB, database *store.Store, pid uint32) string {
	t.Helper()
	var statement string
	if err := database.Pool.QueryRow(context.Background(),
		`select query from pg_stat_activity where pid = $1`, pid).Scan(&statement); err != nil {
		t.Fatalf("read the statement backend %d waits at: %v", pid, err)
	}
	return strings.Join(strings.Fields(statement), " ")
}

func Follow(t testing.TB, database *store.Store, run string, pid uint32, done <-chan error, holds []*Hold) []*Hold {
	t.Helper()
	ctx := context.Background()
	testcleanup.Add(t, func() {
		for _, hold := range holds {
			hold.Release()
		}
	})
	var queued []*Hold
	for {
		var behind []*Hold
		var answer error
		answered := false
		what := fmt.Sprintf("%s to queue behind one of the holds still held, or to answer (it queued behind %s so far)", run, HoldNames(queued))
		testwait.Until(t, what, func() (string, bool) {
			select {
			case answer = <-done:
				answered = true
				return "an answer", true
			default:
			}
			behind = behind[:0]
			for _, hold := range holds {
				if hold.Released() {
					continue
				}
				waits, err := storetest.QueuedBehind(ctx, hold.Tx, pid)
				if err != nil {
					t.Fatalf("read what %s waits on: %v", run, err)
				}
				if waits {
					behind = append(behind, hold)
				}
			}
			if len(behind) == 0 {
				return "no answer, and queued behind none of the holds still held", false
			}
			return "queued behind " + HoldNames(behind), true
		})
		if answered {
			RequireTheStoreLockOrder(t, run, holds, queued)
			if answer != nil {
				t.Fatalf("%s failed after it queued behind %s: %v", run, HoldNames(queued), answer)
			}
			storetest.RequireNoMarkedCause(t, database, run)
			return queued
		}
		if len(behind) > 1 {
			t.Fatalf("%s queued behind %d holds at once (%s), which one statement cannot do", run, len(behind), HoldNames(behind))
		}
		RequireStoppedAt(t, ctx, database, pid, run, behind[0])
		queued = append(queued, behind[0])
		behind[0].Release()
	}
}
