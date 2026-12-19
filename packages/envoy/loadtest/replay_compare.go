package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const (
	replayDrainFile   = "drain.json"
	baseEmbeddingRows = " from public.embeddings where embedded_hash is distinct from content_hash and not dead"
	headEmbeddingRows = " from public.embedding_queue where not dead"

	// Three batches of azureMaxBatchTexts (internal/dispatch/embed/azure.go).
	minBaseReplayPending = 3 * 96
)

func localReplayDB(ctx context.Context, db string) (*pgx.Conn, *stackFile, error) {
	st, err := loadStack(filepath.Join(loadtestRoot(), "stack.json"))
	if err != nil {
		return nil, nil, err
	}
	cfg, err := pgx.ParseConfig(st.Ports.postgresURL())
	if err != nil {
		return nil, nil, err
	}
	cfg.Database = db
	conn, err := pgx.ConnectConfig(ctx, cfg)
	return conn, st, err
}

func replayUsesEmbeddingQueue(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var head bool
	err := conn.QueryRow(ctx, `select to_regclass('public.embedding_queue') is not null`).Scan(&head)
	return head, err
}

type replayDrain struct {
	Start              time.Time             `json:"start"`
	End                time.Time             `json:"end"`
	Seconds            float64               `json:"seconds"`
	Reason             string                `json:"reason"`
	Detail             string                `json:"detail,omitempty"`
	WindowEndBurst     *windowEndBurstRecord `json:"window_end_burst,omitempty"`
	StubLatency        string                `json:"stub_latency,omitempty"`
	EmbeddingDrainedAt *time.Time            `json:"embedding_drained_at,omitempty"`
	PendingAtWindowEnd *int                  `json:"pending_at_window_end,omitempty"`
	PendingReadAt      time.Time             `json:"pending_read_at,omitzero"`
	EmbeddingDrainSecs *float64              `json:"embedding_drain_seconds_from_window_end,omitempty"`
}

func (d replayDrain) backlogAtLeast(minimum int) (bool, error) {
	if d.PendingAtWindowEnd == nil || d.PendingReadAt.IsZero() {
		return false, errors.New("no pending_at_window_end or pending_read_at")
	}
	if *d.PendingAtWindowEnd < minimum {
		return false, nil
	}
	if d.EmbeddingDrainSecs == nil {
		return false, errors.New("no embedding_drain_seconds_from_window_end")
	}
	return true, nil
}

func runReplayCheckBacklog(args []string) error {
	fs := flag.NewFlagSet("replay-check-backlog", flag.ExitOnError)
	step := fs.String("step", "", "read drain.json from this step directory")
	base := fs.Bool("base", false, "require at least three Azure batches rather than any pending work")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *step == "" {
		return errors.New("replay-check-backlog needs -step")
	}
	var drain replayDrain
	if err := readJSONFile(filepath.Join(*step, replayDrainFile), &drain); err != nil {
		return err
	}
	minimum := 1
	if *base {
		minimum = minBaseReplayPending
	}
	enough, err := drain.backlogAtLeast(minimum)
	if err != nil {
		return fmt.Errorf("%s: %w", *step, err)
	}
	_, err = fmt.Printf("%d %t\n", *drain.PendingAtWindowEnd, enough)
	return err
}

func runReplayDrain(args []string) error {
	fs := flag.NewFlagSet("replay-drain", flag.ExitOnError)
	step := fs.String("step", "", "write drain.json to this step directory")
	db := fs.String("db", "dispatch", "database on the local stack")
	bound := fs.Duration("bound", 1800*time.Second, "maximum time to wait")
	baseOracle := fs.String("base-oracle", "", "path to the base coverage oracle SQL")
	headOracle := fs.String("head-oracle", "", "path to the head coverage oracle SQL")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *bound <= 0 || *baseOracle == "" || *headOracle == "" {
		return errors.New("replay-drain needs -base-oracle, -head-oracle and a positive -bound")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *bound)
	defer cancel()
	detail, err := waitReplayDrain(ctx, *db, *baseOracle, *headOracle)
	end := time.Now()
	out := replayDrain{Start: start.UTC(), End: end.UTC(), Seconds: end.Sub(start).Seconds(), Reason: "drained", Detail: detail}
	if err != nil {
		out.Reason = "error"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			out.Reason = "bound"
		}
		if out.Detail == "" {
			out.Detail = err.Error()
		}
	}
	if *step != "" {
		if writeErr := writePGJSON(filepath.Join(*step, replayDrainFile), out); writeErr != nil {
			return writeErr
		}
	}
	if err != nil {
		return fmt.Errorf("replay drain ended at %.3f s (%s): %s: %w", out.Seconds, out.Reason, out.Detail, err)
	}
	return nil
}

const baseDrainPending = `select exists (select` + baseEmbeddingRows + `)`

const upkeepDrainPending = `select exists (
    select from public.search_upkeep_marks where source = any($1)
) or exists (select` + headEmbeddingRows + `)`

func waitReplayDrain(ctx context.Context, db, baseOracle, headOracle string) (string, error) {
	conn, st, err := localReplayDB(ctx, db)
	if err != nil {
		return "", err
	}
	defer conn.Close(context.Background())
	head, err := replayUsesEmbeddingQueue(ctx, conn)
	if err != nil {
		return "", err
	}
	pendingSQL, path := baseDrainPending, baseOracle
	var pendingArgs []any
	if head {
		pendingSQL, path = upkeepDrainPending, headOracle
		pendingArgs = []any{upkeep.OwnSources}
	}
	oracle, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	reader := dispatchCoverage{a: newAPI(fmt.Sprintf("http://127.0.0.1:%d", st.Ports.Dispatch), st.DispatchToken, 1)}
	oracleSQL := string(oracle)
	read := func() (bool, error) {
		var pending bool
		err := conn.QueryRow(ctx, pendingSQL, pendingArgs...).Scan(&pending)
		return pending, err
	}
	checkCoverage := func() (string, error) {
		report, err := reader.readCoverage(ctx)
		if err != nil {
			return err.Error(), nil
		}
		identity := ""
		if report.Identity != nil {
			identity = *report.Identity
		}
		notIndexed := make([]notIndexedCount, 0, len(report.NotIndexed))
		for _, k := range report.NotIndexed {
			notIndexed = append(notIndexed, notIndexedCount{k.Kind, k.Items})
		}
		return compareCoverage(ctx, conn, oracleSQL, identity, coverageKinds(report.Kinds),
			coverageKind{"total", report.Total}, notIndexed)
	}
	var detail string
	for {
		if !procAlive(st.PIDs.Dispatch) {
			return "", fmt.Errorf("Dispatch process %d is not running", st.PIDs.Dispatch)
		}
		pending, err := read()
		if err != nil {
			return detail, err
		}
		if pending {
			detail = "embedding or upkeep work is pending"
		} else {
			detail, err = checkCoverage()
			if err != nil {
				return detail, err
			}
			if detail == "" {
				// Do not accept a sample if new work arrived during the two coverage reads.
				pending, err = read()
				if err != nil {
					return detail, err
				}
				if !pending && ctx.Err() == nil {
					return "", nil
				}
				detail = "new embedding or upkeep work arrived during the coverage reads"
			}
		}
		if !sleepUntil(ctx, time.Now().Add(time.Second)) {
			return detail, ctx.Err()
		}
	}
}

// notIndexedCount is one kind the coverage route names under not_indexed, with its item count.
type notIndexedCount struct {
	kind  string
	items int64
}

// The oracle and the HTTP report read separate snapshots. Compare counts, not the age of
// the oldest lacking item, whose elapsed seconds change even when nothing writes. kinds, total
// and notIndexed are the route's report (dispatchCoverage.readCoverage), as coverageKinds lists
// its kinds.
func compareCoverage(ctx context.Context, conn *pgx.Conn, oracle, identity string, kinds []coverageKind,
	total coverageKind, notIndexed []notIndexedCount) (string, error) {
	rows, err := conn.Query(ctx, oracle, identity)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	type counts struct{ items, current, failed, lacking int64 }
	indexed := make(map[string]counts, 5)
	unindexed := make(map[string]int64, len(notIndexed))
	var oracleTotal counts
	for rows.Next() {
		var kind string
		var idx bool
		var c counts
		var age *int64
		if err := rows.Scan(&kind, &idx, &c.items, &c.current, &c.failed, &age); err != nil {
			return "", err
		}
		if !idx {
			unindexed[kind] = c.items
			continue
		}
		c.lacking = c.items - c.current - c.failed
		indexed[kind] = c
		oracleTotal.items += c.items
		oracleTotal.current += c.current
		oracleTotal.failed += c.failed
		oracleTotal.lacking += c.lacking
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	compare := func(got coverageKind, want counts) string {
		c := counts{got.counts.Items, got.counts.Current, got.counts.Failed, got.counts.Lacking}
		if c != want {
			return fmt.Sprintf("coverage %s: route %+v, oracle %+v", got.name, c, want)
		}
		return ""
	}
	for _, k := range kinds {
		if mismatch := compare(k, indexed[k.name]); mismatch != "" {
			return mismatch, nil
		}
		delete(indexed, k.name)
	}
	if len(indexed) != 0 {
		return fmt.Sprintf("coverage route lacks kinds in oracle: %v", indexed), nil
	}
	for _, k := range notIndexed {
		if n, ok := unindexed[k.kind]; !ok || n != k.items {
			return fmt.Sprintf("coverage %s: route %d, oracle %d (present=%t)", k.kind, k.items, n, ok), nil
		}
		delete(unindexed, k.kind)
	}
	if len(unindexed) != 0 {
		return fmt.Sprintf("coverage route lacks unindexed kinds in oracle: %v", unindexed), nil
	}
	return compare(total, oracleTotal), nil
}

const replayPGCountersSQL = `
select s.relname, s.n_live_tup, s.n_dead_tup, s.n_tup_ins, s.n_tup_upd, s.n_tup_hot_upd,
       pg_relation_size(s.relid),
       case when c.reltoastrelid <> 0 then pg_total_relation_size(c.reltoastrelid) else 0 end,
       pg_indexes_size(s.relid), pg_total_relation_size(s.relid),
       case when s.relname = 'search_upkeep_window_ages'
            then pg_relation_size(to_regclass('public.search_upkeep_window_ages_model')) end
from pg_stat_user_tables s join pg_class c on c.oid = s.relid
where s.schemaname = 'public' and s.relname in
  ('embeddings', 'search_upkeep_window_slots', 'search_upkeep_window_ages', 'search_upkeep_marks')
order by s.relname`

type replayRelationCounters struct {
	LiveRows        int64    `json:"n_live_tup"`
	DeadRows        int64    `json:"n_dead_tup"`
	Inserted        int64    `json:"n_tup_ins"`
	Updated         int64    `json:"n_tup_upd"`
	HOTUpdated      int64    `json:"n_tup_hot_upd"`
	HeapBytes       int64    `json:"heap_bytes"`
	TOASTBytes      int64    `json:"toast_bytes"`
	IndexBytes      int64    `json:"index_bytes"`
	TotalBytes      int64    `json:"total_bytes"`
	ModelIndexBytes *int64   `json:"model_index_bytes,omitempty"`
	HeapPerLiveRow  *float64 `json:"heap_bytes_per_live_row"`
}

type replayPGCounters struct {
	Phase         string                            `json:"phase"`
	At            time.Time                         `json:"at"`
	VectorsStored int64                             `json:"vectors_stored"`
	Relations     map[string]replayRelationCounters `json:"relations"`
}

type replayCounterRows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func readReplayPGCounterRows(rows replayCounterRows, phase string) (replayPGCounters, error) {
	out := replayPGCounters{Phase: phase, At: time.Now().UTC(), Relations: make(map[string]replayRelationCounters, 4)}
	for rows.Next() {
		var name string
		var c replayRelationCounters
		if err := rows.Scan(&name, &c.LiveRows, &c.DeadRows, &c.Inserted, &c.Updated, &c.HOTUpdated,
			&c.HeapBytes, &c.TOASTBytes, &c.IndexBytes, &c.TotalBytes, &c.ModelIndexBytes); err != nil {
			return out, err
		}
		if c.LiveRows > 0 {
			v := float64(c.HeapBytes) / float64(c.LiveRows)
			c.HeapPerLiveRow = &v
		}
		out.Relations[name] = c
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if _, ok := out.Relations["embeddings"]; !ok {
		return out, errors.New("pg_stat_user_tables has no public.embeddings row")
	}
	return out, nil
}

func runReplayPGCounters(args []string) error {
	fs := flag.NewFlagSet("pg-counters", flag.ExitOnError)
	step := fs.String("step", "", "the step directory (required)")
	phase := fs.String("phase", "", "start or end (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *step == "" || (*phase != pgSizePhaseStart && *phase != pgSizePhaseEnd) {
		return errors.New("pg-counters needs -step and -phase start|end")
	}
	var through *time.Time
	if *phase == pgSizePhaseEnd {
		end, err := readReplayDrainEnd(*step)
		if err != nil {
			return err
		}
		through = &end
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
	defer cancel()
	conn, _, err := localReplayDB(ctx, "dispatch")
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(ctx, replayPGCountersSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	out, err := readReplayPGCounterRows(rows, *phase)
	if err != nil {
		return err
	}
	var unstamped int64
	if err := conn.QueryRow(ctx, `
		select count(*) filter (where $1::timestamptz is null or committed_at <= $1),
		       count(*) filter (where committed_at is null)
		from (select pg_xact_commit_timestamp(xid::xid) as committed_at from public.loadtest_replay_stores) stores`,
		through).Scan(&out.VectorsStored, &unstamped); err != nil {
		return err
	}
	if unstamped != 0 {
		return fmt.Errorf("%d stored vectors have no commit timestamp", unstamped)
	}
	return writePGJSON(filepath.Join(*step, "pg-counters-"+*phase+".json"), out)
}

type replayReceiptKey struct{ XID, Issue, Hash string }

type replayWitness struct {
	Key      replayReceiptKey
	Baseline string
	Commit   *time.Time
}

type replayReceipt struct {
	Key    replayReceiptKey
	Commit *time.Time
}

type replayEnqueueLag struct {
	Available bool     `json:"available"`
	Reason    string   `json:"reason,omitempty"`
	Owed      int      `json:"owed"`
	Misses    int      `json:"misses"`
	P95       *float64 `json:"p95_seconds"`
	P99       *float64 `json:"p99_seconds"`
}

func measureReplayEnqueueLag(writes []replayWitness, receipts []replayReceipt, through time.Time) (replayEnqueueLag, error) {
	out := replayEnqueueLag{Available: true}
	byWrite := make(map[replayReceiptKey][]time.Time)
	for _, r := range receipts {
		if r.Commit == nil {
			return out, fmt.Errorf("enqueue receipt for transaction %s has no commit timestamp", r.Key.XID)
		}
		if !r.Commit.After(through) {
			byWrite[r.Key] = append(byWrite[r.Key], *r.Commit)
		}
	}
	last := make(map[string]string)
	var delays []float64
	for _, w := range writes {
		if w.Commit == nil {
			return out, fmt.Errorf("write witness for transaction %s has no commit timestamp", w.Key.XID)
		}
		if w.Commit.After(through) {
			continue
		}
		prior, seen := last[w.Key.Issue]
		if !seen {
			prior = w.Baseline
		}
		last[w.Key.Issue] = w.Key.Hash
		if w.Key.Hash == prior {
			continue
		}
		out.Owed++
		matches := byWrite[w.Key]
		if len(matches) == 0 {
			out.Misses++
			continue
		}
		lag := matches[0].Sub(*w.Commit).Seconds()
		if lag < 0 {
			return out, fmt.Errorf("enqueue receipt predates write transaction %s", w.Key.XID)
		}
		delays = append(delays, lag)
		byWrite[w.Key] = matches[1:]
	}
	if len(delays) > 0 {
		slices.Sort(delays)
		p95, p99 := pct(delays, 95), pct(delays, 99)
		out.P95, out.P99 = &p95, &p99
	}
	return out, nil
}

const replayWitnessSQL = `
select w.xid::text, w.issue_key, w.text_hash, coalesce(s.text_hash, ''),
       pg_xact_commit_timestamp(w.xid::xid) as committed_at
from public.loadtest_replay_writes w
left join public.loadtest_replay_issue_hashes s using (issue_key)
order by committed_at, w.id`

const replayReceiptSQL = `
select write_xid::text, id, content_hash, pg_xact_commit_timestamp(xmin) as committed_at
from public.search_upkeep_enqueues
where kind = 'issue' and write_xid is not null and outcome in ('queued', 'satisfied')
  and write_xid in (select xid from public.loadtest_replay_writes)
order by committed_at`

func readReplayDrainEnd(step string) (time.Time, error) {
	var drain replayDrain
	if err := readJSONFile(filepath.Join(step, replayDrainFile), &drain); err != nil {
		return time.Time{}, err
	}
	if drain.End.IsZero() {
		return time.Time{}, errors.New("drain.json has no end time")
	}
	return drain.End, nil
}

func runReplayEnqueueLag(args []string) error {
	fs := flag.NewFlagSet("enqueue-lag", flag.ExitOnError)
	step := fs.String("step", "", "the step directory containing drain.json (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *step == "" {
		return errors.New("enqueue-lag needs -step")
	}
	through, err := readReplayDrainEnd(*step)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
	defer cancel()
	conn, _, err := localReplayDB(ctx, "dispatch")
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	var available bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.search_upkeep_enqueues') is not null`).Scan(&available); err != nil {
		return err
	}
	path := filepath.Join(*step, "enqueue-lag.json")
	if !available {
		return writePGJSON(path, replayEnqueueLag{Reason: "this build has no search_upkeep_enqueues table"})
	}
	rows, err := tx.Query(ctx, replayWitnessSQL)
	if err != nil {
		return err
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (w replayWitness, err error) {
		err = row.Scan(&w.Key.XID, &w.Key.Issue, &w.Key.Hash, &w.Baseline, &w.Commit)
		return
	})
	if err != nil {
		return err
	}
	rows, err = tx.Query(ctx, replayReceiptSQL)
	if err != nil {
		return err
	}
	receipts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r replayReceipt, err error) {
		err = row.Scan(&r.Key.XID, &r.Key.Issue, &r.Key.Hash, &r.Commit)
		return
	})
	if err != nil {
		return err
	}
	out, err := measureReplayEnqueueLag(writes, receipts, through)
	if err != nil {
		return err
	}
	return writePGJSON(path, out)
}
