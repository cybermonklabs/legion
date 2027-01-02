package outbox

import (
	"context"
	"fmt"
	"maps"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func measureBacklog(b *testing.B, database *store.Store, deps Deps, want map[string]int64) {
	b.Helper()
	var plan []string
	if err := pgx.BeginFunc(b.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(b.Context(), "set local cursor_tuple_fraction = 1"); err != nil {
			return err
		}
		rows, err := tx.Query(b.Context(),
			"explain (analyze, buffers) declare "+owedCursor+" no scroll cursor for "+owedCountSQL, model.RecordEventTypes)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		b.Fatalf("explain the count's cursor: %v", err)
	}
	b.Log(strings.Join(plan, "\n"))

	began := time.Now()
	if err := readOwed(b.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		oldest, err := reader.oldest(ctx)
		if err == nil && oldest == nil {
			err = fmt.Errorf("the read found nothing owed")
		}
		return err
	}); err != nil {
		b.Fatalf("read the oldest: %v", err)
	}
	oldest := time.Since(began)

	var slowest time.Duration
	for b.Loop() {
		readBegan := time.Now()
		got := unsentCounts(b, deps)
		took := time.Since(readBegan)
		if !maps.Equal(got, want) {
			b.Fatalf("the read counted %v, want %v", got, want)
		}
		b.Logf("a whole read took %s", took)
		slowest = max(slowest, took)
	}
	b.ReportMetric(float64(oldest.Milliseconds()), "ms/oldest")
	b.ReportMetric(float64(slowest.Milliseconds()), "ms/slowest")
}

type timedHolders struct {
	RoleHolders
	silent bool
	given  []time.Duration
}

func (c *timedHolders) Holder(ctx context.Context, role string) (envoy.RoleHolder, error) {
	given := time.Duration(math.MaxInt64)
	if deadline, bounded := ctx.Deadline(); bounded {
		given = time.Until(deadline)
	}
	c.given = append(c.given, given)
	if c.silent {
		<-ctx.Done()
		return envoy.RoleHolder{}, ctx.Err()
	}
	return c.RoleHolders.Holder(ctx, role)
}

// The holder of a role whose read does not answer is waited for no longer than the backlog's own
// budget. Where that holder decides what an event owes, since a session wrote it, the read serves
// nothing and counts one failure, and the first read that is answered serves every kind again. A
// loaded machine can spend a short budget before the read asks for the holder, so the budget doubles
// until one read has asked.
func TestAStuckHolderEndsTheBacklogReadAtItsDeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})
	deps := withHeldRoles(Deps{Store: database})
	holders := &timedHolders{RoleHolders: deps.RoleHolders}
	deps.RoleHolders = holders
	requireUnsent(t, deps, "with the holder answered", map[string]int64{sendOwnerTopic: 1, sendRoleForward: 1})

	read, registry := servedBacklog(ampleBudget)
	at := read.clock.Now()
	read.readAt(t.Context(), deps, at)
	requireBacklogSample(t, registry, "with the holder answered", true, 0)

	holders.silent, holders.given = true, nil
	failures := 0.0
	for read.budget = 250 * time.Millisecond; ; read.budget *= 2 {
		read.readAt(t.Context(), deps, at)
		failures++
		requireBacklogSample(t, registry, "with the holder silent", false, failures)
		if len(holders.given) != 0 {
			break
		}
	}
	if given := holders.given[0]; given > read.budget {
		t.Fatalf("the holder's read was given %s, want no more than the backlog's budget of %s", given, read.budget)
	}

	holders.silent = false
	read.budget = ampleBudget
	read.readAt(t.Context(), deps, at)
	requireBacklogSample(t, registry, "once the holder answers again", true, failures)
}
