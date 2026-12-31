package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMeasureTheLongestListWithoutWriters(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("project", `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	exec("who", `alter table graph_tuples alter column who drop not null`)
	for first := 1; first < 100000; first += 5000 {
		exec("events", `insert into events (project_key, seq, type, actor, payload, notify)
		select 'CORE', g, 'test.tuple', jsonb_build_object('kind', 'session', 'id', md5(g::text), 'owner', 'alice'), jsonb_build_object('pad', repeat('x', 600)), false from generate_series($1::int, $1::int + 4999) g`, first)
	}
	for _, size := range []int{5, 100, 1000, 10000} {
		for first := 1; first <= size; first += 2500 {
			exec("tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'block', 'CORE/' || size || '#b' || g, 'part_of', 'artifact', 'CORE/' || size, now(), e.actor, e.id
		from (select $1::int as size) s cross join generate_series($2::int, least($1::int, $2::int + 2499)) g
		join lateral (select id, actor from events where id = (select min(id) from events) + (g * 7919) % 100000) e on true`, size, first)
		}
	}
	exec("statistics", `analyze graph_tuples, events`)
	request := storetest.Request(t, database).Pool
	viewer := store.WithViewer(ctx, store.Viewer{Person: "carol", Sees: []string{"CORE"}})
	whole := `select distinct on (t.kind, t.from_kind, t.from_id) ` + tupleColumns + ` from graph_tuples t
		where t.to_kind = $1 and t.to_id = $2 and t.to_kind <> 'value' and ($3::text[] is null or t.kind = any($3::text[])) order by t.kind, t.from_kind, t.from_id, t.seq desc`
	median := func(read func() (int, error), want int) time.Duration {
		t.Helper()
		var took []time.Duration
		for range 21 {
			began := time.Now()
			found, err := read()
			if err != nil || found != want {
				t.Fatalf("read %d rows, %v, want %d", found, err, want)
			}
			took = append(took, time.Since(began))
		}
		for i := range took {
			for j := i; j > 0 && took[j] < took[j-1]; j-- {
				took[j], took[j-1] = took[j-1], took[j]
			}
		}
		return took[len(took)/2]
	}
	sizes := []struct {
		id   string
		rows int
	}{{"CORE/5", 5}, {"CORE/100", 100}, {"CORE/1000", 1000}, {"CORE/10000", 10000}}
	before := map[string]time.Duration{}
	for _, size := range sizes {
		before[size.id] = median(func() (int, error) {
			rows, err := request.Query(viewer, `select * from (`+whole+`) newest where asserted order by kind, from_kind, from_id`, "artifact", size.id, []string{"part_of"})
			if err != nil {
				return 0, err
			}
			tuples, err := scanTuples(rows)
			return len(tuples), err
		}, size.rows)
		full := median(func() (int, error) {
			tuples, err := CurrentIn(viewer, request, "artifact", size.id, []string{"part_of"})
			return len(tuples), err
		}, size.rows)
		t.Logf("COST rows %d the statement before %v this head, whole rows %v", size.rows, before[size.id], full)
	}
	for first := 0; first < 20000; first += 2500 {
		exec("take the writers", `update graph_tuples set who = null where seq > (select min(seq) from graph_tuples) + $1 - 1 and seq < (select min(seq) from graph_tuples) + $1 + 2500`, first)
	}
	exec("take the last writers", `update graph_tuples set who = null where who is not null`)
	exec("vacuum", `vacuum (analyze) graph_tuples`)
	for _, size := range sizes {
		short := median(func() (int, error) {
			tuples, err := CurrentIn(viewer, request, "artifact", size.id, []string{"part_of"})
			return len(tuples), err
		}, size.rows)
		t.Logf("COST rows %d the statement before, whole rows %v this head, no writer %v", size.rows, before[size.id], short)
	}
}
