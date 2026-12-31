package delivery

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type failingCalls struct {
	mu        sync.Mutex
	nth       map[string]int
	matching  map[string]*regexp.Regexp
	made      map[string]int
	refusedBy map[string][]string
}

func (f *failingCalls) failNth(guid string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nth == nil {
		f.nth = map[string]int{}
	}
	f.nth[guid] = n
}

func (f *failingCalls) failMatching(guid string, sql *regexp.Regexp) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.matching == nil {
		f.matching = map[string]*regexp.Regexp{}
	}
	f.matching[guid] = sql
}

func (f *failingCalls) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nth, f.matching = nil, nil
}

func (f *failingCalls) calls(guid string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.made[guid]
}

func (f *failingCalls) refused(guid string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refusedBy[guid])
}

func (f *failingCalls) start(ctx context.Context, sql string) context.Context {
	guid := deliveryIDOf(ctx)
	if guid == "" {
		return ctx
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.made == nil {
		f.made, f.refusedBy = map[string]int{}, map[string][]string{}
	}
	f.made[guid]++
	matching := f.matching[guid]
	if f.nth[guid] != f.made[guid] && (matching == nil || !matching.MatchString(sql)) {
		return ctx
	}
	f.refusedBy[guid] = append(f.refusedBy[guid], sql)
	refused, cancel := context.WithCancel(ctx)
	cancel()
	return refused
}

func (f *failingCalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return f.start(ctx, data.SQL)
}

func (f *failingCalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *failingCalls) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var queued []string
	for _, query := range data.Batch.QueuedQueries {
		queued = append(queued, query.SQL)
	}
	return f.start(ctx, strings.Join(queued, ";\n"))
}

func (f *failingCalls) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (f *failingCalls) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (f *failingCalls) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return f.start(ctx, data.TableName.Sanitize())
}

func (f *failingCalls) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

func TestAFailingCallFailsOnlyItsOwnDelivery(t *testing.T) {
	t.Parallel()
	database, ctx := deliveryTestPool(t)
	if _, err := database.Exec(ctx, `create table failing_calls_test (n integer)`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []struct {
		name string
		call func(context.Context, *store.Pool) error
	}{
		{"a statement", func(ctx context.Context, pool *store.Pool) error {
			_, err := pool.Exec(ctx, `insert into failing_calls_test values (1)`)
			return err
		}},
		{"a batch", func(ctx context.Context, pool *store.Pool) error {
			batch := &pgx.Batch{}
			batch.Queue(`select 1`)
			batch.Queue(`insert into failing_calls_test values (1)`)
			return pool.SendBatch(ctx, batch).Close()
		}},
		{"a copy", func(ctx context.Context, pool *store.Pool) error {
			_, err := pool.CopyFrom(ctx, pgx.Identifier{"failing_calls_test"}, []string{"n"}, pgx.CopyFromRows([][]any{{1}}))
			return err
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			failing := &failingCalls{}
			pool := storetest.Traced(t, database, failing, nil)
			failed := func(guid string) bool { return kind.call(withDeliveryID(t.Context(), guid), pool) != nil }

			failing.failNth("fails", 2)
			for n := 1; n <= 3; n++ {
				if got := failed("fails"); got != (n == 2) {
					t.Errorf("call %d of the delivery whose second call fails: failed %t", n, got)
				}
				if failed("passes") {
					t.Errorf("call %d of the other delivery failed", n)
				}
			}
			if fails, passes := failing.calls("fails"), failing.calls("passes"); fails != 3 || passes != 3 {
				t.Errorf("counted %d calls of the one delivery and %d of the other, want 3 of each", fails, passes)
			}

			failing.failMatching("fails", regexp.MustCompile(`failing_calls_test`))
			for n := 1; n <= 2; n++ {
				if !failed("fails") {
					t.Errorf("matching call %d of the delivery passed before the release", n)
				}
			}
			if _, err := pool.Exec(withDeliveryID(t.Context(), "fails"), `select 1`); err != nil {
				t.Errorf("a call that does not match failed: %v", err)
			}
			if failed("passes") || failed("") {
				t.Error("a matching call of the other delivery, or of none, failed")
			}
			failing.release()
			if failed("fails") {
				t.Error("a matching call failed after the release")
			}
			if refused := failing.refused("fails"); len(refused) != 3 {
				t.Errorf("the delivery's refused calls are %q, want 3", refused)
			}
		})
	}
}
