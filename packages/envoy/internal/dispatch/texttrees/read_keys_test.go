package texttrees

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A statement of ReadKeys ends at its own bound (readKeysBound), before its client's deadline and
// within the 5 s a transaction of Dispatch keeps: while another transaction holds text_trees ACCESS
// EXCLUSIVE, the read waits for the table, and PostgreSQL ends it at its statement_timeout with
// 57014. It runs on a connection that has read the tree before, so its statement is prepared there
// and waits as it binds, and on one that has never read, so it waits as PostgreSQL parses it, in
// the round trip pgx sends before the one that runs it; the caller gives up at 7 s, past both, so
// a read with no bound in force at its wait answers its caller's end instead.
func TestAReadOfStoredTreesEndsAtItsBound(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const text = "A text whose tree the bound test reads."
	if err := New(database.Pool).Store(ctx, pmdoc.DisplayBody, text); err != nil {
		t.Fatalf("store the tree: %v", err)
	}
	prepared := New(storetest.SingleConnection(t, database).Pool)
	unprepared := New(storetest.SingleConnection(t, database).Pool)
	key := Key{Sum: pmdoc.TextSum(text), Mode: pmdoc.DisplayBody}
	if stored, err := prepared.ReadKeys(ctx, []Key{key}); err != nil || len(stored) != 1 {
		t.Fatalf("the read before the table is held = %d trees, %v; want the one stored", len(stored), err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table text_trees in access exclusive mode`); err != nil {
		t.Fatalf("hold text_trees: %v", err)
	}
	for _, connection := range []struct {
		name   string
		reader Table
	}{
		{"on a connection that prepared it", prepared},
		{"on a connection that never read it", unprepared},
	} {
		caller, cancel := context.WithTimeout(ctx, 7*time.Second)
		started := time.Now()
		_, err = connection.reader.ReadKeys(caller, []Key{key})
		elapsed := time.Since(started)
		cancel()
		if store.ReadSQLState(err).Code() != "57014" || elapsed >= readKeysDeadline {
			t.Fatalf("the read %s beside the held table answered after %s with %v; want PostgreSQL to end it at its %s bound with 57014, before the client's %s deadline",
				connection.name, elapsed, err, readKeysBound, readKeysDeadline)
		}
		t.Logf("the read %s ended after %s with %v", connection.name, elapsed, err)
	}
}

// readKeysStatements records the arguments of each statement of ReadKeys a traced pool sends,
// alone at the present or in a batch at a cut.
type readKeysStatements struct {
	mu   sync.Mutex
	args [][]any
}

func (s *readKeysStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.record(data.SQL, data.Args)
	return ctx
}

func (*readKeysStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*readKeysStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *readKeysStatements) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.record(data.SQL, data.Args)
}

func (s *readKeysStatements) record(sql string, args []any) {
	if sql != readKeysQuery {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.args = append(s.args, args)
}

func (*readKeysStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// readKeysStatementPages is the most pages one statement of ReadKeys may touch and still end cold
// within its own bound, readKeysBound, inside the 5 s each transaction keeps, at the 0.687 ms Cloud
// SQL took in production for each page read.
const readKeysStatementPages = float64(readKeysBound / (687 * time.Microsecond))

// A read of stored trees touches pages in step with its keys, not with the table: each key is a
// descent of the primary key's index to a leaf of its own and a heap page, wherever its sum falls
// among the table's rows. So a read is sent in statements of at most readKeysSlice keys, and each
// touches at most readKeysStatementPages pages, counted by EXPLAIN (ANALYZE, BUFFERS) as hit or
// read: the pages a cold cache reads from storage, at most. 3,000 trees asked for among 600,000
// stored, every two hundredth, are read whole, and one statement over all of them touches more
// than that. Each statement is explained with sequential scans off: on a table as large as
// production's PostgreSQL reads the keys through the primary key's index, and this table is small
// enough that it might scan it whole instead.
func TestEachStatementOfAReadOfStoredTreesStaysWithinItsPages(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const stored, every = 600_000, 200
	var keys []Key
	for n := 0; n < stored; n += every {
		keys = append(keys, Key{Sum: sha256.Sum256(fmt.Appendf(nil, "stored text %d", n)), Mode: pmdoc.DisplayBody})
	}
	// text_trees is partitioned by version, so the rows go in as a store puts them: through the
	// insert that makes the version's partition first (store.InsertTextTrees).
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.InsertTextTrees(ctx, database.Pool, version, func(ctx context.Context) error {
		_, err := database.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree)
			select sha256(convert_to('stored text ' || n, 'UTF8')), $1, $2, '{"type":"doc"}'
			from generate_series(0, $3 - 1) n`, int16(pmdoc.DisplayBody), version, stored)
		return err
	}); err != nil {
		t.Fatalf("store the trees: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze text_trees`); err != nil {
		t.Fatal(err)
	}
	statements := &readKeysStatements{}
	read, err := New(storetest.TracedStore(t, database, statements).Pool).ReadKeys(ctx, keys)
	if err != nil || len(read) != len(keys) {
		t.Fatalf("the read of %d trees answered %d, %v; want every one", len(keys), len(read), err)
	}
	pages := func(args []any) float64 {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		var plan []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+readKeysQuery, args...).Scan(&plan); err != nil {
			t.Fatalf("explain the read: %v", err)
		}
		var parsed []struct {
			Plan struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Plan"`
		}
		if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
			t.Fatalf("decode the plan: %v", err)
		}
		return parsed[0].Plan.Hit + parsed[0].Plan.Read
	}
	if len(statements.args) == 0 {
		t.Fatal("the read sent no statement the test saw")
	}
	for at, args := range statements.args {
		asked := len(args[1].([][]byte))
		touched := pages(args)
		if touched > readKeysStatementPages {
			t.Errorf("statement %d of the read asked for %d trees and touched %.0f pages, want at most %.0f", at, asked, touched, readKeysStatementPages)
		}
		t.Logf("statement %d of the read asked for %d trees and touched %.0f pages, %.1f a tree", at, asked, touched, touched/float64(asked))
	}
	whole := make([][]byte, len(keys))
	modes := make([]int16, len(keys))
	for n, key := range keys {
		sum := key.Sum
		whole[n], modes[n] = sum[:], int16(key.Mode)
	}
	if touched := pages([]any{pmdoc.DisplayTreeVersionNow(), whole, modes}); touched <= readKeysStatementPages {
		t.Errorf("one statement over all %d trees touched %.0f pages, at most %.0f: the test shows nothing a statement of fewer trees holds", len(keys), touched, readKeysStatementPages)
	} else {
		t.Logf("one statement over all %d trees touched %.0f pages", len(keys), touched)
	}
}
