//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// Each background transaction that runs a statement past the role's default carries a bound of its
// own, read inside the transaction the code opens: a page of the suggestion outcome sweep
// (beginSuggestionPage) and a project's refresh of its term statistics (beginSearchTermRefresh).
// The pool's own is the role's default before and after each: `set local` leaves the pooled
// connection as it found it.
func TestTheBackgroundTransactionsRunUnderTheirOwnBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, transaction := range []struct {
		name  string
		begin func(context.Context, *store.Pool) (pgx.Tx, error)
		bound time.Duration
	}{
		{"a page of the suggestion outcome sweep", asks.BeginSuggestionPageForTest, asks.SuggestionPageStatementTimeoutForTest},
		{"a project's refresh of its term statistics", search.BeginSearchTermRefreshForTest, search.SearchTermRefreshStatementTimeoutForTest},
	} {
		if before := storetest.StatementTimeoutIn(t, database.Pool, "on the pool before "+transaction.name); before != store.RoleStatementTimeout {
			t.Fatalf("statement_timeout = %s on the pool before %s, want the role's default %s, or this test reads nothing",
				before, transaction.name, store.RoleStatementTimeout)
		}
		tx, err := transaction.begin(ctx, database.Pool)
		if err != nil {
			t.Fatalf("begin %s: %v", transaction.name, err)
		}
		if inside := storetest.StatementTimeoutIn(t, tx, "inside "+transaction.name); inside != transaction.bound {
			_ = tx.Rollback(ctx)
			t.Fatalf("statement_timeout = %s inside %s, want its own bound, %s", inside, transaction.name, transaction.bound)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("end %s: %v", transaction.name, err)
		}
		if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after "+transaction.name); after != store.RoleStatementTimeout {
			t.Fatalf("statement_timeout = %s on the pool after %s, want the role's default %s: set local must not follow a pooled connection",
				after, transaction.name, store.RoleStatementTimeout)
		}
	}
}

// An issue's read at a cut runs its first batch, whose statements read the history the shadows put
// in front of the tables they name, under issueReadAtCutStatementTimeout, not the role's default.
// At a cut the decorator runs the batch in a read-only transaction of its own, and the bound is read
// there, by a statement queued after it (boundIssueReadAtCut). The read itself sends the bound
// first: the statements of its read at a cut, traced, open with it once the decorator has begun
// the batch's transaction, and the read of the present sends none. The pool's own is the role's
// default after.
func TestAnIssueReadAtACutRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	atCut := asof.WithCut(ctx, apitest.DatabaseCut(t, database))
	bound := store.StatementTimeoutSetting(issues.IssueReadAtCutStatementTimeoutForTest)

	batch := &pgx.Batch{}
	issues.BoundIssueReadAtCutForTest(atCut, batch)
	var inside time.Duration
	batch.Queue(`select setting::bigint from pg_settings where name = 'statement_timeout'`).QueryRow(func(row pgx.Row) error {
		var milliseconds int64
		err := row.Scan(&milliseconds)
		inside = time.Duration(milliseconds) * time.Millisecond
		return err
	})
	if err := database.Pool.SendBatch(atCut, batch).Close(); err != nil {
		t.Fatalf("send a batch at a cut: %v", err)
	}
	if inside != issues.IssueReadAtCutStatementTimeoutForTest {
		t.Fatalf("statement_timeout = %s inside the issue read's first batch at a cut, want its own bound, %s", inside, issues.IssueReadAtCutStatementTimeoutForTest)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the read at a cut"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read at a cut, want the role's default %s", after, store.RoleStatementTimeout)
	}
	present := &pgx.Batch{}
	issues.BoundIssueReadAtCutForTest(ctx, present)
	if present.Len() != 0 {
		t.Fatalf("an issue's read of the present queues %d statements to bound its first batch, want none: it runs under the role's default", present.Len())
	}

	counter := &apitest.StatementCounter{}
	read := testserver.DirectServer(core.Deps{Store: storetest.TracedStore(t, database, counter)})
	for _, at := range []struct {
		name  string
		ctx   context.Context
		first bool
	}{{"at a cut", atCut, true}, {"of the present", ctx, false}} {
		since := counter.Mark()
		if _, err := api.ServerReadIssuePartsForTest(read, at.ctx, model.Actor{}, "BOUND-1", issues.EveryIssueReadPartForTest); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read an issue no row holds %s: %v, want pgx.ErrNoRows", at.name, err)
		}
		counter.Mu.Lock()
		sent := counter.Sent[since:]
		if len(sent) > 0 && strings.HasPrefix(sent[0].Sql, "begin") {
			sent = sent[1:]
		}
		opens := len(sent) > 0 && sent[0].Sql == bound
		counter.Mu.Unlock()
		if opens != at.first {
			t.Fatalf("the issue's read %s opens with its bound %t, want %t: %v", at.name, opens, at.first, sent)
		}
	}
}

// The priorities read's full statement runs read-only under priorityReadStatementTimeout, not the
// role's default: priorityReadBatch sends it in one pipeline behind the set_configs that make its
// transaction read-only and bound it, and a statement queued after it in that pipeline, in the same
// implicit transaction, reads both. readPriorities sends that pipeline with priorityReadQuery: its
// statements, traced, are the two set_configs and then that statement. The pool's own are the
// role's default and read-write after.
func TestThePrioritiesReadRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	var answer issues.PriorityReadAnswerForTest
	batch := issues.PriorityReadBatchForTest(issues.PriorityReadQueryForTest, []string{}, nil, &answer)
	var inside time.Duration
	var readOnly string
	batch.Queue(`select (select setting::bigint from pg_settings where name = 'statement_timeout'), current_setting('transaction_read_only')`).
		QueryRow(func(row pgx.Row) error {
			var milliseconds int64
			err := row.Scan(&milliseconds, &readOnly)
			inside = time.Duration(milliseconds) * time.Millisecond
			return err
		})
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the priorities read's pipeline: %v", err)
	}
	if inside != issues.PriorityReadStatementTimeoutForTest || readOnly != "on" {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %s in the priorities read's pipeline, want its own bound, %s, and on",
			inside, readOnly, issues.PriorityReadStatementTimeoutForTest)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the priorities read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the priorities read, want the role's default %s", after, store.RoleStatementTimeout)
	}
	if err := database.Pool.QueryRow(ctx, `show transaction_read_only`).Scan(&readOnly); err != nil || readOnly != "off" {
		t.Fatalf("transaction_read_only = %s (%v) on the pool after the priorities read, want off", readOnly, err)
	}

	counter := &apitest.StatementCounter{}
	since := counter.Mark()
	if _, _, err := api.ServerReadPrioritiesForTest(testserver.DirectServer(core.Deps{Store: storetest.TracedStore(t, database, counter)}), ctx, nil, nil, false); err != nil {
		t.Fatalf("read the priorities: %v", err)
	}
	counter.Mu.Lock()
	sent := counter.Sent[since:]
	counter.Mu.Unlock()
	bounded := false
	for index := 2; index < len(sent); index++ {
		if sent[index].Sql == issues.PriorityReadQueryForTest &&
			sent[index-2].Sql == store.ReadOnlyConfig &&
			sent[index-1].Sql == store.StatementTimeoutConfig(issues.PriorityReadStatementTimeoutForTest) {
			bounded = true
		}
	}
	if !bounded {
		t.Fatalf("readPriorities sent no priorityReadQuery just after the set_configs of its read-only bound: %v", sent)
	}
}
