package hnswfreeze

import (
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// wornPartitions makes partitions of meaning_vectors, each with a graph, and removes rows from them
// on one session, which sends its counts to the statistics at once.
type wornPartitions struct {
	t    *testing.T
	conn *pgxpool.Conn
}

func newWornPartitions(t *testing.T, db *store.Store) wornPartitions {
	t.Helper()
	conn, err := db.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	return wornPartitions{t, conn}
}

func (w wornPartitions) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.conn.Exec(testwait.Context(w.t), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

func (w wornPartitions) make(partition string, rows int) {
	w.t.Helper()
	w.exec(`create table public.` + partition + ` partition of public.meaning_vectors for values in ('` + partition + `')
		with (autovacuum_enabled = false)`)
	w.exec(`insert into public.meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select $1, 'issue', 'row-' || i, 'row-' || i, 'm', (array[i::real] || array_fill(1::real, array[1535]))::public.halfvec(1536)
		from generate_series(1, $2::int) i`, partition, rows)
	w.exec(`create index on public.` + partition + ` using hnsw (embedding_prefix public.halfvec_cosine_ops)`)
}

func (w wornPartitions) remove(partition string, rows int) {
	w.t.Helper()
	w.exec(`delete from public.`+partition+` where id in (select id from public.`+partition+` order by id limit $1)`, rows)
	w.exec(`select pg_stat_force_next_flush()`)
	w.exec(`select 1`)
	var dead int
	if err := w.conn.QueryRow(testwait.Context(w.t), `select pg_stat_get_dead_tuples($1::text::regclass)`, "public."+partition).Scan(&dead); err != nil || dead != rows {
		w.t.Fatalf("the statistics count %d dead rows in %s (%v), want %d", dead, partition, err, rows)
	}
}

// cleanings is the lines of the vacuum step in output, each as "table outcome index_scans".
func cleanings(output string) (lines []string) {
	for _, line := range dispatchlog.ServerLinesEitherForm(output) {
		if line.Message != "dispatch: meaning graph vacuum" {
			continue
		}
		table, _ := line.Field("table")
		outcome, _ := line.Field("outcome")
		scans, _ := line.Field("index_scans")
		lines = append(lines, strings.TrimSpace(table+" "+outcome+" "+scans))
	}
	return lines
}

// TestThePassVacuumsTheWornMeaningPartitions: a pass vacuums a partition with 150 dead rows and its
// graph, leaves one with 149, one vacuumed a moment ago and one that another session holds locked,
// and takes the last two once their time has come, the smaller one first.
func TestThePassVacuumsTheWornMeaningPartitions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const worn, few, rested, locked = "meaning_vectors_p_worn", "meaning_vectors_p_few", "meaning_vectors_p_a_rested", "meaning_vectors_p_z_locked"
	partitions := newWornPartitions(t, db)
	for partition, rows := range map[string]int{worn: 200, few: 200, rested: 900, locked: 200} {
		partitions.make(partition, rows)
	}
	partitions.exec(`vacuum public.` + rested)
	partitions.remove(worn, cleanDeadRows)
	partitions.remove(few, cleanDeadRows-1)
	partitions.remove(rested, cleanDeadRows)
	partitions.remove(locked, cleanDeadRows)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.`+locked+` in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}

	pass := func(when string, rest time.Duration, want ...string) {
		t.Helper()
		var output logtest.Buffer
		w := Worker{Pool: db.Pool, Threshold: math.MaxInt64, Logger: slog.New(slog.NewTextHandler(&output, nil)), rest: rest}
		w.Pass(ctx)
		if got := cleanings(output.String()); !slices.Equal(got, want) {
			t.Fatalf("%s the pass vacuumed %q, want %q:\n%s", when, got, want, output.String())
		}
	}
	pass("with one partition locked", 0, "public."+worn+" done 1", "public."+locked+" lock_not_taken")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pass("with the lock free and the rest over", time.Nanosecond, "public."+locked+" done 1", "public."+rested+" done 1")
	pass("with no worn partition left", time.Nanosecond)
}

// TestAPassCleansTheMeaningPartitionItFroze: the freeze leaves the dead entries in a partition's
// graph and the statistics without a dead row, so the same pass vacuums the partition again.
func TestAPassCleansTheMeaningPartitionItFroze(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const frozen = "meaning_vectors_p_frozen"
	partitions := newWornPartitions(t, db)
	partitions.make(frozen, 50)
	partitions.remove(frozen, 10)
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	var froze bool
	for _, line := range dispatchlog.ServerLinesEitherForm(output.String()) {
		table, _ := line.Field("table")
		if table != "public."+frozen {
			continue
		}
		switch line.Message {
		case "dispatch: HNSW freeze":
			outcome, _ := line.Field("outcome")
			scans, _ := line.Field("index_scans")
			froze = outcome == "done" && scans == "0"
		case "dispatch: meaning graph vacuum":
			if dead, _ := line.Field("dead_rows"); dead != "0" {
				t.Errorf("control: after the freeze the statistics count %s dead rows, want 0", dead)
			}
		}
	}
	if !froze || !slices.Contains(cleanings(output.String()), "public."+frozen+" done 1") {
		t.Fatalf("the pass froze the partition: %t, and vacuumed %q; want the partition frozen and its graph cleaned:\n%s", froze, cleanings(output.String()), output.String())
	}
}

// TestTheMeaningGraphVacuumPausesAsAnAutovacuumDoes reads back what the step sets on its session.
func TestTheMeaningGraphVacuumPausesAsAnAutovacuumDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var manual, automatic, own string
	if err := conn.QueryRow(ctx, `select current_setting('vacuum_cost_delay'), current_setting('autovacuum_vacuum_cost_delay'),
		current_setting('vacuum_cost_limit')`).Scan(&manual, &automatic, &own); err != nil {
		t.Fatal(err)
	}
	if manual == automatic {
		t.Fatalf("control: this server gives a manual VACUUM and an autovacuum the same pause, %s", manual)
	}
	var delay, limit string
	if err := conn.QueryRow(ctx, vacuumAtAutovacuumsPace).Scan(&delay, &limit); err != nil {
		t.Fatal(err)
	}
	if delay != automatic || limit != own {
		t.Errorf("the step's VACUUMs pause %s at a cost of %s, want an autovacuum's %s and %s", delay, limit, automatic, own)
	}
}
