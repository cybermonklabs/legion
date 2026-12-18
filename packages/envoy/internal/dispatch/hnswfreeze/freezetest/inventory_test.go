package freezetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A server builds each project's meaning-vector graph on its own, so an HNSW heap can join the
// catalog after the first pass logged its inventory. The check holds the line to the population the
// pass could read: every heap present before the process started, nothing the catalog lacks.
func TestTheInventoryCheckAcceptsAnHNSWHeapThatAppearsAfterTheFirstPass(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`create table public.inv_before (embedding vector(3))`)
	exec(`create index on public.inv_before using hnsw (embedding vector_cosine_ops)`)
	var log bytes.Buffer
	h := Harness{
		DB: db,
		Start: func(string, map[string]string) (Process, error) {
			return Process{Logs: func() string { return log.String() }, Stop: func() error { return nil }}, nil
		},
		// No real server: a check that is not ready yet would wait forever, so report it.
		Wait: func(_ context.Context, what string, ready func() (bool, error)) error {
			done, err := ready()
			if err == nil && !done {
				err = errors.New(what + " is not ready")
			}
			return err
		},
	}
	p, err := h.start(ctx, "inventory", 1, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.HNSWAtStart, "public.embeddings") || !slices.Contains(p.HNSWAtStart, "public.inv_before") || slices.Contains(p.HNSWAtStart, "public.inv_after") {
		t.Fatalf("the population before start is %v, want embeddings and inv_before and no inv_after", p.HNSWAtStart)
	}
	pass := func(tables ...string) {
		t.Helper()
		type entry struct {
			Table string `json:"table"`
			Age   int64  `json:"age"`
		}
		entries := []entry{}
		for _, table := range tables {
			entries = append(entries, entry{table, 7})
		}
		encoded, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		log.Reset()
		slog.New(slog.NewTextHandler(&log, nil)).Info(inventoryMessage, "threshold", 1, "tables", string(encoded))
	}
	pass("public.embeddings", "public.inv_before")
	// What a server's graph build does after the pass.
	exec(`create table public.inv_after (embedding vector(3))`)
	exec(`create index on public.inv_after using hnsw (embedding vector_cosine_ops)`)
	if err := h.inventory(ctx, p); err != nil {
		t.Fatalf("a first pass that read every heap present at start was refused once another heap joined: %v", err)
	}
	pass("public.embeddings", "public.inv_before", "public.inv_after")
	if err := h.inventory(ctx, p); err != nil {
		t.Fatalf("a first pass that also read the heap that joined was refused: %v", err)
	}
	var refused *Failure
	pass("public.embeddings")
	if err := h.inventory(ctx, p); !errors.As(err, &refused) || refused.Predicate != "inventory" {
		t.Fatalf("an inventory omitting a heap present at start returned %v, want the inventory predicate", err)
	}
	pass("public.embeddings", "public.inv_before", "public.inv_gone")
	if err := h.inventory(ctx, p); !errors.As(err, &refused) || refused.Predicate != "inventory" {
		t.Fatalf("an inventory naming a heap the catalog lacks returned %v, want the inventory predicate", err)
	}
}

// The seed's driver holds ordinary autovacuum off every HNSW heap on the migrated database, before
// the seeder makes any project's partition. The first server builds that partition's graph later,
// and Seed holds autovacuum off it again before its baseline.
func TestHoldingAutovacuumAgainCoversAPartitionWhoseGraphCameAfterPreparation(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	held := func(table string) bool {
		t.Helper()
		var off bool
		if err := db.Pool.QueryRow(ctx, `select coalesce('autovacuum_enabled=false' = any(reloptions), false)
			from pg_class where oid = $1::regclass`, table).Scan(&off); err != nil {
			t.Fatal(err)
		}
		return off
	}
	if _, err := HoldOrdinaryAutovacuum(ctx, db); err != nil {
		t.Fatal(err)
	}
	if !held("public.embeddings") {
		t.Fatal("preparation left ordinary autovacuum on embeddings")
	}
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('HOLD', 'Hold', 'alice@d.example')`,
		`update meaning_vectors_fill set done = true, paused = false, requires_backup = false`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 1 {
		t.Fatalf("built %v (%v), want HOLD's graph", built, err)
	}
	if held("public.meaning_vectors_p_hold") {
		t.Fatal("control: the partition made after preparation already had autovacuum held off")
	}
	heaps, err := HoldOrdinaryAutovacuum(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !held("public.meaning_vectors_p_hold") {
		t.Fatalf("holding again over %v left ordinary autovacuum on the partition whose graph came later", heaps)
	}
}
