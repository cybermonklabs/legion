package upkeep_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const repairKinds = `('document_block', 'comment_block', 'message_block', 'ask_part')`

type repairLog struct {
	slog.Handler
	mu   *sync.Mutex
	seen map[string]int
}

func (h repairLog) Enabled(context.Context, slog.Level) bool { return true }

func (h repairLog) Handle(_ context.Context, record slog.Record) error {
	if !strings.Contains(record.Message, "membership repair") {
		return nil
	}
	line := record.Message
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "error" || attr.Key == "kind" || attr.Key == "reason" {
			line += " | " + attr.Key + "=" + attr.Value.String()[:min(150, len(attr.Value.String()))]
		}
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[line]++
	return nil
}

func named(t *testing.T, f *fixture, name string) *store.Store {
	return storetest.Reopened(t, f.Store, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = name
	})
}

func number64(text string) float64 {
	n, _ := strconv.ParseFloat(text, 64)
	return n
}

func postgresCPU(t *testing.T, postmaster string) map[string]float64 {
	t.Helper()
	const ticks = 100
	used := map[string]float64{}
	files, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		line := string(data)
		pid, rest := strings.Fields(line)[0], strings.Fields(line[strings.LastIndex(line, ")")+1:])
		own := (number64(rest[11]) + number64(rest[12])) / ticks
		switch {
		case pid == postmaster:
			used[pid] = own + (number64(rest[13])+number64(rest[14]))/ticks
		case rest[1] == postmaster:
			used[pid] = own
		}
	}
	return used
}

func init() {
	joinedRepair = joinedRepairHook{fill: repairFill, start: repairStart, cost: repairCost, blocks: repairBlocks}
}

func repairFill(t *testing.T, f *fixture, issues []model.Issue) {
	t.Helper()
	for d := range 150 {
		var body strings.Builder
		for s := range 5 + d*7%60 {
			fmt.Fprintf(&body, "## Section %d of document %d\n\n%s\n\n", s, d, strings.Repeat(fmt.Sprintf("word%d of section %d says something. ", d, s), 14))
		}
		f.create(t, fmt.Sprintf("Filled %d", d), body.String())
	}
	keys := keysOf(issues)
	exec(t, f.Pool, `insert into comments (issue_key, author, body) select ($1::text[])[1 + n % $2::int], '{"kind":"user","id":"alice"}',
		(select string_agg('Paragraph ' || p || ' of item ' || n || ' says ' || repeat('window writer holds the lock until commit ', 4 + (n * p) % 9), E'\n\n')
		from generate_series(1, case when n % 100 < 80 then 1 + n % 4 when n % 100 < 98 then 8 else 40 end) p) from generate_series(1, 6000) n`, keys, len(keys))
}

func repairStart(t *testing.T, f *fixture) (func(context.Context) (string, error), func()) {
	t.Helper()
	log := repairLog{slog.DiscardHandler, new(sync.Mutex), map[string]int{}}
	server, spoiler := named(t, f, "probe-repair"), named(t, f, "probe-spoil")
	service := docs.New(docs.Deps{Store: server, Events: events.NewBroker(), Origins: text.NewOrigins("https://dispatch.example"), Settle: time.Hour, Logger: slog.New(log)})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	var state *docs.WindowMembershipRepair
	var whole, left int
	var spoiled int64
	var began time.Time
	var took []string
	var owners int
	again := func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, spoiler.Pool, func(tx pgx.Tx) error {
			for _, statement := range []string{
				`set local session_replication_role = replica`,
				`/* the test spoils */ delete from embedding_window_membership_owed`,
				`/* the test spoils */ update embedding_window_membership_repair set writers_drained_at = default, seed_kind = default, after_id = default, completed_at = default where id`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			tag, err := tx.Exec(ctx, `/* the test spoils */ update embeddings e set covers = array['obsolete'] from (
				select kind, id from embeddings where kind in `+repairKinds+` and hashtext(id) % 3 <> 0 order by kind, id for update skip locked) s where (e.kind, e.id) = (s.kind, s.id)`)
			spoiled += tag.RowsAffected()
			return err
		})
	}
	step := func(ctx context.Context) (string, error) {
		if state == nil {
			if err := again(ctx); err != nil {
				return "the test spoils the windows", err
			}
			if err := server.Pool.QueryRow(ctx, `select (select count(*) from comments) + (select count(*) from messages) + (select count(*) from asks) + (select count(*) from artifacts where kind = 'doc')`).Scan(&owners); err != nil {
				return "count the owners", err
			}
			state, began = &docs.WindowMembershipRepair{}, time.Now()
			return "the test spoils the windows", nil
		}
		progressed, err := service.ReconcileWindowMembership(ctx, state)
		if err != nil {
			return "step of the repair", err
		}
		var complete bool
		if err := server.Pool.QueryRow(ctx, `select completed_at is not null from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
			return "read whether the repair is complete", err
		}
		if complete {
			var still int
			if err := server.Pool.QueryRow(ctx, `select count(*) from embeddings where covers = array['obsolete']`).Scan(&still); err != nil {
				return "count what is left", err
			}
			whole, left, state = whole+1, left+still, nil
			took = append(took, fmt.Sprintf("%.1fs/%d owners/%.1fms each", time.Since(began).Seconds(), owners, time.Since(began).Seconds()*1000/float64(max(owners, 1))))
			return "whole repair", nil
		}
		if progressed {
			return "step with work", nil
		}
		return "step without work", nil
	}
	report := func() {
		var now, open, reasons int
		if err := server.Pool.QueryRow(context.Background(), `select (select count(*) from embeddings where covers = array['obsolete']),
			count(*) filter (where reason is null), count(reason) from embedding_window_membership_owed`).Scan(&now, &open, &reasons); err != nil {
			t.Error(err)
		}
		t.Logf("RESULT %s repair: %d whole repairs in %v; %d windows spoiled by the test, %d of them left after a whole repair; when the load stopped %d still spoiled, %d owners open, %d with a reason", t.Name(), whole, took, spoiled, left, now, open, reasons)
		if left != 0 {
			t.Errorf("a whole repair left %d spoiled windows", left)
		}
		log.mu.Lock()
		defer log.mu.Unlock()
		for _, line := range slices.Sorted(maps.Keys(log.seen)) {
			t.Logf("RESULT %s repair said %d times: %s", t.Name(), log.seen[line], line)
		}
	}
	return step, report
}

func repairCost(t *testing.T, f *fixture) func(time.Duration) {
	t.Helper()
	var backend string
	must(t, f.Pool.QueryRow(t.Context(), `select pg_backend_pid()::text`).Scan(&backend))
	data, err := os.ReadFile("/proc/" + backend + "/stat")
	if err != nil {
		t.Fatalf("the server's processes are not visible here, so its CPU cannot be read: %v", err)
	}
	postmaster := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])[1]
	before := postgresCPU(t, postmaster)
	return func(took time.Duration) {
		after := postgresCPU(t, postmaster)
		rows, err := f.Pool.Query(context.Background(), `select pid::text, case when application_name like 'probe-%' then application_name when backend_type = 'client backend' then 'saves, upkeep worker, embedder, window pass' else 'the server itself' end from pg_stat_activity`)
		must(t, err)
		owner := map[string]string{}
		var pid, name string
		_, err = pgx.ForEachRow(rows, []any{&pid, &name}, func() error { owner[pid] = name; return nil })
		must(t, err)
		total, shares := 0.0, map[string]float64{}
		for pid, used := range after {
			used -= before[pid]
			total += used
			name, known := owner[pid]
			if !known {
				name = "the server itself"
			}
			shares[name] += used
		}
		t.Logf("RESULT %s cost: the database used %.1f s of CPU in %.1f s, %.3f cores", t.Name(), total, took.Seconds(), total/took.Seconds())
		for _, name := range slices.Sorted(maps.Keys(shares)) {
			t.Logf("RESULT %s cost: %s %.3f cores", t.Name(), name, shares[name]/took.Seconds())
		}
	}
}

const (
	blockSeconds = 20
	blockWarmUp  = 30
	blockPairs   = 14
)

func repairBlocks(t *testing.T, f *fixture, inner func(context.Context) (string, error)) (int, func(context.Context) (string, error), func(context.Context), func(*joinedTally)) {
	t.Helper()
	var backend string
	must(t, f.Pool.QueryRow(t.Context(), `select pg_backend_pid()::text`).Scan(&backend))
	data, err := os.ReadFile("/proc/" + backend + "/stat")
	must(t, err)
	postmaster := strings.Fields(string(data)[strings.LastIndex(string(data), ")")+1:])[1]
	cpu := func() (total float64) {
		for _, used := range postgresCPU(t, postmaster) {
			total += used
		}
		return total
	}
	random := rand.New(rand.NewSource(7301))
	var on []bool
	for range blockPairs {
		first := random.Intn(2) == 0
		on = append(on, first, !first)
	}
	type span struct {
		from, to time.Time
		what     string
	}
	var mu sync.Mutex
	var steps []span
	var start time.Time
	at := func(moment time.Time) int {
		since := moment.Sub(start) - blockWarmUp*time.Second
		if start.IsZero() || since < 0 {
			return -1
		}
		return min(int(since/(blockSeconds*time.Second)), len(on))
	}
	step := func(ctx context.Context) (string, error) {
		mu.Lock()
		block := at(time.Now())
		mu.Unlock()
		if block >= 0 && (block == len(on) || !on[block]) {
			return "switched off", nil
		}
		from := time.Now()
		what, err := inner(ctx)
		mu.Lock()
		steps = append(steps, span{from, time.Now(), what})
		mu.Unlock()
		return what, err
	}
	marks := make([]float64, len(on)+1)
	begin := func(ctx context.Context) {
		mu.Lock()
		start = time.Now()
		mu.Unlock()
		go func() {
			for i := range marks {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(start.Add(time.Duration(blockWarmUp+i*blockSeconds) * time.Second))):
				}
				used := cpu()
				mu.Lock()
				marks[i] = used
				mu.Unlock()
			}
		}()
	}
	report := func(saves *joinedTally) {
		mu.Lock()
		defer mu.Unlock()
		quantiles := func(times []time.Duration) string {
			slices.Sort(times)
			if len(times) == 0 {
				return "n=0"
			}
			q := func(q float64) float64 {
				return float64(times[min(len(times)-1, int(q*float64(len(times))))].Microseconds()) / 1000
			}
			return fmt.Sprintf("n=%d p50=%.2f p95=%.2f p99=%.2f max=%.1f", len(times), q(0.5), q(0.95), q(0.99), q(1))
		}
		inBlock := make([][]time.Duration, len(on))
		var beside, between []time.Duration
		for i, began := range saves.starts {
			block := at(began)
			if block < 0 || block >= len(on) {
				continue
			}
			ended := began.Add(saves.times[i])
			if began.Sub(start.Add(time.Duration(blockWarmUp+block*blockSeconds)*time.Second)) < 3*time.Second {
				continue
			}
			inBlock[block] = append(inBlock[block], saves.times[i])
			if on[block] {
				if slices.ContainsFunc(steps, func(s span) bool { return s.from.Before(ended) && s.to.After(began) }) {
					beside = append(beside, saves.times[i])
				} else {
					between = append(between, saves.times[i])
				}
			}
		}
		for i := range on {
			work, held := 0, time.Duration(0)
			for _, s := range steps {
				if at(s.from) == i {
					held += s.to.Sub(s.from)
					if s.what == "step with work" {
						work++
					}
				}
			}
			t.Logf("BLOCK %d pair %d on %t cores=%.3f steps=%d busy=%.2f %s", i, i/2, on[i], (marks[i+1]-marks[i])/blockSeconds, work, held.Seconds(), quantiles(inBlock[i]))
		}
		t.Logf("BLOCKS in the blocks with the repair, saves that met a step: %s", quantiles(beside))
		t.Logf("BLOCKS in the blocks with the repair, saves between steps: %s", quantiles(between))
	}
	return blockWarmUp + blockPairs*2*blockSeconds + 1, step, begin, report
}
