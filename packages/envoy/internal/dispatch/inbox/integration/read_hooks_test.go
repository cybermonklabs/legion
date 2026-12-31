//go:build testhooks

package integration_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestReadIsTwoStatementsOverOneSnapshot: with 499 asks and 2,002 threads, the list sends two
// statements of the Inbox over one snapshot, with and without trees, in each of its two shapes,
// each forced: where the importer begins first (inbox.WithImportFirst), two repeatable-read
// transactions, the second beginning with the snapshot the first exports, seven statements in all;
// on a pool of one connection, which the exporter holds, the exporter's own transaction
// reads both, five statements in all. The counts alone send the two counting
// statements side by side and no transaction at all.
func TestReadIsTwoStatementsOverOneSnapshot(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for range 497 {
		created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
			"question": "Another?", "asked_of": alice, "actor": sessionActor,
		}, ""))
	}
	exec(t, s.db, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		select $1, gen_random_uuid(), 'comment', 'CORE', $2, now() - (n || ' seconds')::interval,
		       case when n % 4 = 0 then now() - interval '1 day' else now() end
		from generate_series(1, 2000) n`, alice, s.issue)
	if err := testdb.ExecSetupMaintenance(t.Context(), s.db.Pool, `analyze asks, user_threads`); err != nil {
		t.Fatalf("analyze the seeded asks and threads: %v", err)
	}
	recorded := &statements{}
	shared := storetest.Traced(t, s.db.Pool, recorded, nil)
	single := storetest.Reopened(t, s.db, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = recorded
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	}).Pool
	// Each pool opens its connections on a read before the counted ones, so no connection's setup
	// is counted as the read's.
	for _, warm := range []struct {
		ctx  context.Context
		pool *store.Pool
	}{{inbox.WithImportFirst(t.Context()), shared}, {t.Context(), single}} {
		if _, err := inbox.Read(warm.ctx, warm.pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)); err != nil {
			t.Fatal(err)
		}
	}
	type shape struct {
		name                                 string
		pool                                 *store.Pool
		ctx                                  context.Context
		countsOnly                           bool
		exports, imports, begins, statements int
	}
	for _, want := range []shape{
		{"import", shared, inbox.WithImportFirst(t.Context()), false, 1, 1, 2, 7},
		{"one connection", single, t.Context(), false, 1, 0, 1, 5},
		{"counts", shared, t.Context(), true, 0, 0, 0, 2},
	} {
		for _, trees := range []bool{false, true} {
			r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
			r.CountsOnly, r.Trees = want.countsOnly, trees
			before := recorded.count()
			page, err := inbox.Read(want.ctx, want.pool, r)
			if err != nil {
				t.Fatalf("%s, trees %t: %v", want.name, trees, err)
			}
			sent := recorded.since(before)
			var reads, exports, imports, begins int
			for _, statement := range sent {
				switch {
				case strings.HasPrefix(statement, "with recursive"):
					reads++
				case statement == "select pg_export_snapshot()":
					exports++
				case strings.HasPrefix(statement, "begin isolation level repeatable read read only"):
					begins++
					if strings.Contains(statement, "; set transaction snapshot '") {
						imports++
					}
				}
			}
			if reads != 2 || exports != want.exports || imports != want.imports || begins != want.begins || len(sent) != want.statements {
				t.Fatalf("%s, trees %t: %d reads, %d exports, %d imports, %d repeatable-read begins, %d statements; want 2, %d, %d, %d, %d:\n%v",
					want.name, trees, reads, exports, imports, begins, len(sent), want.exports, want.imports, want.begins, want.statements, sent)
			}
			if !want.countsOnly && (len(page.Asks) != 499 || len(page.Threads) < 2002) {
				t.Fatalf("%s: Read answered %d asks and %d threads, want 499 and at least 2,002", want.name, len(page.Asks), len(page.Threads))
			}
		}
	}
}

func (s *statements) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func TestReadWhoseImporterIsRefusedAConnectionAnswersTheWholePage(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	bounded := storetest.WithConnectionWaits(t, s.db, connwait.Bounds{First: 50 * time.Millisecond, Later: 100 * time.Millisecond}, 3).Pool
	storetest.HoldConnections(t, bounded, 1)
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	want := read(t, s.db.Pool, r)
	var got inbox.Page
	var err error
	var over bool
	accesslog.HandlerOn("/inbox", http.HandlerFunc(func(_ http.ResponseWriter, served *http.Request) {
		got, err = inbox.Read(inbox.WithImportFirst(served.Context()), bounded, r)
		over = accesslog.TimingOf(served.Context()).RefusedWait()
	}), nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/inbox", nil))
	if err != nil {
		t.Fatalf("read the Inbox with one connection to have: %v", err)
	}
	if over {
		t.Error("the importer's refused wait ends the later waits of the request, which has its page")
	}
	if !reflect.DeepEqual(entryKeys(got), entryKeys(want)) || !reflect.DeepEqual(got.Counts, want.Counts) || got.Total != want.Total {
		t.Errorf("with one connection to have, the page is %v, counts %+v, total %d; want %v, %+v, %d",
			entryKeys(got), got.Counts, got.Total, entryKeys(want), want.Counts, want.Total)
	}
}
