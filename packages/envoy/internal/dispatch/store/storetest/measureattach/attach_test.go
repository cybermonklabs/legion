//go:build testhooks

package measureattach_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
)

const (
	largestProjectVectors = 5_400_000
	rowsLeftForTheAttach  = 500
	seedConnections       = 4
)

const (
	vectorColumns = `(project_key, kind, id, owner_id, author_kind, model, embedding)`
	vectorModel   = `'azure:theorem-dispatch-models.services.ai.azure.com/embed-v-4-0'`
	vectorOwner   = `lpad(to_hex(n / 15), 8, '0') || '-0000-4000-8000-000000000001'`
	blockOfOwner  = `'#' || lpad(to_hex(n), 8, '0') || '-0000-4000-8000-000000000002'`
)

func seedVectors(t *testing.T, pool *store.Pool, table string, count int) {
	t.Helper()
	documents := count / 100 * 65
	var workers sync.WaitGroup
	for worker := range seedConnections {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for _, part := range []struct {
				kind, prefix string
				from, to     int
			}{{"document_block", "", 0, documents}, {"comment_block", "comment/", documents, count}} {
				share := (part.to - part.from) / seedConnections
				holdmeasure.Seed(t, pool, `insert into public.`+table+` `+vectorColumns+`
					select 'BIGP', $1, $2 || `+vectorOwner+` || `+blockOfOwner+`, `+vectorOwner+`, 'session', `+vectorModel+`, v.embedding
					from (select array_fill(0.01::real, array[1536])::halfvec(1536) as embedding) v, generate_series($3::int, $4::int - 1) n`,
					part.kind, part.prefix, part.from+worker*share, part.from+(worker+1)*share)
			}
		}()
	}
	workers.Wait()
}

func deleteVectors(t *testing.T, pool *store.Pool, pages int) {
	t.Helper()
	share := pages/seedConnections + 1
	var workers sync.WaitGroup
	for worker := range seedConnections {
		workers.Add(1)
		go func() {
			defer workers.Done()
			holdmeasure.Seed(t, pool, fmt.Sprintf(`delete from public.meaning_vectors_default where ctid >= '(%d,0)'::tid and ctid < '(%d,0)'::tid`, worker*share, (worker+1)*share))
		}()
	}
	workers.Wait()
}

func pagesRead(t *testing.T, pool *store.Pool, table string) int64 {
	t.Helper()
	var read int64
	if err := pool.QueryRow(context.Background(), `select heap_blks_read + heap_blks_hit from pg_statio_user_tables where schemaname = 'public' and relname = $1`, table).Scan(&read); err != nil {
		t.Fatal(err)
	}
	return read
}

func measureAttach(t *testing.T, name string, moved, held int) {
	began := time.Now()
	note := func(what string) {
		t.Logf("MEASURE seed | %s | %s | after s %.0f", name, what, time.Since(began).Seconds())
	}
	db := storetest.Open(t)
	const partition = "meaning_vectors_p_bigp"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('BIGP', 'BIGP', 'alice@example.test')`,
		`create table public.` + partition + ` (like public.meaning_vectors including all) with (vacuum_index_cleanup = on)`,
		`alter table public.` + partition + ` add constraint ` + partition + `_project_check check (project_key = 'BIGP')`,
		`alter table public.` + partition + ` alter column embedding set storage extended`,
		`alter table public.meaning_vectors_default alter column embedding set storage extended`,
		`alter table public.` + partition + ` set (autovacuum_enabled = off)`,
		`alter table public.meaning_vectors_default set (autovacuum_enabled = off)`,
	} {
		holdmeasure.Seed(t, db.Pool, statement)
	}
	seedVectors(t, db.Pool, partition, held)
	note("the partition is filled")
	seedVectors(t, db.Pool, "meaning_vectors_default", moved)
	note("the default partition is filled")
	var pages int
	if err := db.Pool.QueryRow(t.Context(), `select (pg_relation_size('public.meaning_vectors_default') / 8192)::int`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	deleteVectors(t, db.Pool, pages)
	note("the moved vectors are deleted from the default partition")
	holdmeasure.Seed(t, db.Pool, `insert into public.meaning_vectors_default `+vectorColumns+`
		select 'BIGP', 'document_block', 'f' || right(`+vectorOwner+`, 35) || `+blockOfOwner+`, 'f' || right(lpad(to_hex(n), 8, '0'), 7) || '-0000-4000-8000-000000000001', 'session', `+vectorModel+`,
			(select array_agg(random()::real) from generate_series(1, 1536) d where n > 0)::halfvec(1536)
		from generate_series(1, $1::int) n`, rowsLeftForTheAttach)
	holdmeasure.Seed(t, db.Pool, `analyze public.meaning_vectors_default`)
	walk := time.Now()
	holdmeasure.Seed(t, db.Pool, `select count(*) from (select from public.meaning_vectors_default where project_key >= 'BIGP' and project_key <= 'BIGP' order by project_key, kind, id limit 501) waiting`)
	t.Logf("MEASURE walk | %s | the read of the waiting rows that the last fill step makes, without a project lock | ms %s", name, holdmeasure.Millis(time.Since(walk)))
	tracer := &holdmeasure.Tracer{}
	traced := storetest.TracedStore(t, db, tracer)
	defaultRead, partitionRead := pagesRead(t, db.Pool, "meaning_vectors_default"), pagesRead(t, db.Pool, partition)
	note("ready")
	err := traced.AttachMeaningVectorPartitionForMeasure(t.Context(), "BIGP")
	label := fmt.Sprintf("meaning-vector-attach, %s: %d vectors moved, %d left for the attach, default partition of %d pages, %d vectors in the partition", name, moved, rowsLeftForTheAttach, pages, held)
	holds := tracer.Holds()
	t.Logf("MEASURE holds | %s | %d | error %v", label, len(holds), err)
	for _, hold := range holds {
		hold.Report(t, label, []holdmeasure.Starter{
			{Name: "move the last rows", Contains: "with waiting as materialized"},
			{Name: "make the unchecked table", Contains: "_unchecked"},
			{Name: "attach the partition", Contains: "attach partition"},
			{Name: "commit", Contains: "=commit"},
		})
		hold.List(t, "meaning-vector-attach, "+name, 20)
	}
	if err != nil {
		t.Errorf("MEASURE failed | %v", err)
		return
	}
	var attached bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (select from pg_inherits where inhrelid = to_regclass($1))`, "public."+partition).Scan(&attached); err != nil || !attached {
		t.Errorf("MEASURE failed | attached %t, %v", attached, err)
	}
	for range 50 {
		if pagesRead(t, db.Pool, "meaning_vectors_default") > defaultRead {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("MEASURE pages | %s | read by the step: default partition %d, the project's partition %d", label, pagesRead(t, db.Pool, "meaning_vectors_default")-defaultRead, pagesRead(t, db.Pool, partition)-partitionRead)
}

func TestMeasureTheAttachOfTodaysLargestProject(t *testing.T) {
	measureAttach(t, "today", largestProjectVectors, largestProjectVectors)
}

func TestMeasureTheAttachOfTenTimesTodaysLargestProject(t *testing.T) {
	measureAttach(t, "ten times", 10*largestProjectVectors, largestProjectVectors)
}
