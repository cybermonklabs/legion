package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeUnfilledSource writes issues, comments and documents that have vectors which meaning_vectors lacks, as a
// source has them whose server never ran its fill. With begun, the fill stopped after the second of three issues,
// and the first one's vector is gone until a server repairs its owner.
func writeUnfilledSource(t *testing.T, ctx context.Context, database *store.Store, begun bool) {
	t.Helper()
	writeSmallCopySource(t, database, "FIL", 3)
	exec := func(what, sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("embed the source", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select w.kind, w.id, 'text', 'h', 'h', 'm', array_fill(0.01::real, array[1536])::vector, w.project_key, now() from (
			select 'issue' as kind, key as id, project_key from issues
			union all select 'comment_block', 'comment/' || c.id || '#b1', i.project_key from comments c join issues i on i.key = c.issue_key
			union all select 'document_block', a.id || '#b1', i.project_key from artifacts a join issues i on i.key = a.issue_key where a.kind = 'doc') w
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`)
	exec("empty the repairs", `delete from meaning_vectors_owner_repairs`)
	if begun {
		exec("take the vectors of two issues", `delete from meaning_vectors where kind = 'issue' and id in ('FIL-1', 'FIL-3')`)
		exec("queue an owner's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'FIL-1')`)
		exec("stop the fill", `update meaning_vectors_fill set kind = 'issue', id = 'FIL-2', done = false, paused = true, requires_backup = true, backup_ref = 'a backup'`)
		return
	}
	exec("empty the vectors", `delete from meaning_vectors`)
	exec("leave the fill as a migration does", `update meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, backup_ref = null`)
}

// readVectorCopies counts the vectors that a search reads from meaning_vectors, and those of them that it lacks or
// holds otherwise than embeddings. The two hold a replica's vector with unlike rounding.
func readVectorCopies(t *testing.T, ctx context.Context, pool *store.Pool) (vectors, amiss int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where v.id is null or v.embedding::vector(1536) <=> e.embedding > 0.0001)
		from embeddings e cross join lateral meaning_vectors_owner(e.kind, e.id) o
		left join meaning_vectors v on v.project_key = o.project_key and v.kind = e.kind and v.id = e.id
		where e.embedding is not null and e.model is not null`).Scan(&vectors, &amiss); err != nil {
		t.Fatal(err)
	}
	return vectors, amiss
}

// TestTheMultiplyStartsWithTheSourcesFills multiplies a scrubbed source whose vector fill never began or stopped
// halfway and which lacks indexes that its migrations declare. Each replica then has each vector, the fill is over
// for a server, and no index is owed. A run that is stopped inside the fill is taken up where it stopped.
func TestTheMultiplyStartsWithTheSourcesFills(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		begun    bool
		multiple int
	}{{false, 2}, {true, 3}, {false, 1}} {
		t.Run(fmt.Sprintf("begun %t, multiple %d", c.begun, c.multiple), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			writeUnfilledSource(t, ctx, database, c.begun)
			// The multiply drops every index of graph_tuples and builds it again, and none of embeddings_dead_model.
			if _, err := database.Pool.Exec(ctx, `drop index graph_tuples_requirement_check_in, embeddings_dead_model`); err != nil {
				t.Fatal(err)
			}
			source, amiss := readVectorCopies(t, ctx, database.Pool)
			if amiss == 0 {
				t.Fatalf("premise: the source lacks %d of its %d vectors, want some", amiss, source)
			}
			opts := copyOptions{ScrubOnly: true, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
			opts.Probe = ownServerProbe{pgCopyProbe{pool: database.Pool}, nil}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("the scrub alone: %v", err)
			}

			opts.ScrubOnly, opts.Multiple, opts.StopAfterSteps = false, c.multiple, 2
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the multiply stopped inside the fill ended with %v, want errCopyStopped", err)
			}
			if held, amiss := readVectorCopies(t, ctx, database.Pool); held != source || amiss == 0 {
				t.Fatalf("the stopped multiply holds %d vectors and lacks %d copies, want the source's %d and some", held, amiss, source)
			}
			if _, err := database.Pool.Exec(ctx, `
				create function loadtest_refuse_restart() returns trigger language plpgsql as $$ begin raise exception 'the fill starts again'; end $$;
				create trigger loadtest_refuse_restart before update on meaning_vectors_fill for each row
					when (new.kind = '' and old.kind <> '') execute function loadtest_refuse_restart()`); err != nil {
				t.Fatal(err)
			}
			opts.StopAfterSteps = 0
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("the multiply taken up again: %v", err)
			}

			if held, amiss := readVectorCopies(t, ctx, database.Pool); held != c.multiple*source || amiss != 0 {
				t.Errorf("the copy holds %d vectors and lacks %d copies, want %d times the source's %d and none", held, amiss, c.multiple, source)
			}
			var ready bool
			if err := database.Pool.QueryRow(ctx, `select done and not paused from meaning_vectors_fill`).Scan(&ready); err != nil || !ready {
				t.Errorf("a server reads the copy's fill as ended and open: %t, %v", ready, err)
			}
			if owed, err := database.OwedIndexes(ctx); err != nil || len(owed) > 0 {
				t.Errorf("the copy owes the indexes %v, %v; want none", owed, err)
			}
		})
	}
}
