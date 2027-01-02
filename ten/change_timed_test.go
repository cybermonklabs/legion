package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// Half of the 5 s a step may hold an owner's lock: production's database is slower than a test server.
	lockHoldLimit = 2500 * time.Millisecond
	// Beside a writer that never pauses, one hold takes a read of the document and the last batch.
	lockHoldLimitBesideWriter = 4500 * time.Millisecond
	lockHoldStop              = 10 * time.Minute
	lockHoldRepeats           = 3

	// A backend reports its counts at most once a second while it works, and an idle one after 10 s.
	statsReportBusy = 1500 * time.Millisecond
	statsReportIdle = 11 * time.Second

	// The precision of the times that the test prints.
	lockHoldsReadEvery = 10 * time.Millisecond

	lockHoldsIssue   = "CORE-1"
	lockHoldsCited   = "CORE-2"
	firstCitedIssue  = 100
	mostCitingBlocks = pmdoc.MaxDocumentElements / 4
)

// lockHoldPlanTasks is how many plan tasks one change replaces: LOCK_HOLDS_PLAN_TASKS, or the most that the
// limits hold for.
var lockHoldPlanTasks = 1600

type lockRow struct {
	name  string
	probe bool
	// batches says that the row's step writes the block index, in batches where the pass knows them.
	batches bool
	cites   int
	run     func(h *lockHolds, t *testing.T, run int)
}

var lockRows = []lockRow{
	{name: "1a", batches: true, run: (*lockHolds).everyBlockNew},
	{name: "1b", batches: true, run: (*lockHolds).everyBlockReplaced},
	{name: "1c", batches: true, cites: mostCitingBlocks, run: (*lockHolds).everyCitingBlockReplaced},
	{name: "1d", batches: true, run: (*lockHolds).everyPlanTaskAndBlockReplaced},
	{name: "2a", batches: true, run: (*lockHolds).newBlocksBesideAnAgent},
	{name: "2b", batches: true, run: (*lockHolds).newBlocksBesideAWriterThatNeverPauses},
	{name: "2c", batches: true, cites: mostCitingBlocks, run: (*lockHolds).citingBlocksBesideAnAgent},
	{name: "3", batches: true, run: (*lockHolds).citingBlocksBesideSettlements},
	{name: "4", run: (*lockHolds).windowsOfEmptyHeadings},
	{name: "5", cites: mostCitingBlocks, run: (*lockHolds).settlementAndNotice},
	{name: "P2", batches: true, run: (*lockHolds).everyBlockMoves},
	{name: "P2w", batches: true, run: (*lockHolds).everyBlockMovesBesideAWriterThatNeverPauses},
	{name: "A", probe: true, run: (*lockHolds).probeLastBatch},
	{name: "B", probe: true, cites: mostCitingBlocks, run: (*lockHolds).probeOwnTargets},
	{name: "C", probe: true, cites: mostTaskLinks, run: (*lockHolds).probePlanTasksFullOfLinks},
	{name: "R", probe: true, cites: mostCitingBlocks, run: (*lockHolds).probeReads},
}

// TestMeasureLockHolds fills the block index's tables with LOCK_HOLDS_COPIES copies of one document of 2,100
// blocks, then measures how long the server's own steps hold the lock of a document's issue.
// LOCK_HOLDS_DATABASE takes the place of the copies: it names a database of the same server that holds its rows
// already, and that the test writes to.
// LOCK_HOLDS_ROWS names the rows to run (every row but the probes when it is not set),
// LOCK_HOLDS_REPEAT how often each runs (3 when it is not set) and LOCK_HOLDS_PLAN_TASKS how many
// plan tasks a change replaces (1,600 when it is not set).
//
//nolint:paralleltest // its bounds are wall-clock times, which a test beside it would lengthen.
func TestMeasureLockHolds(t *testing.T) {
	copies, rows, repeats := lockHoldsAsked(t)
	sizes, all := lockBatches.sizes(t)
	h := openLockHolds(t, copies, rows)
	for index, size := range sizes {
		if index > 0 {
			rows = slices.DeleteFunc(slices.Clone(rows), func(row lockRow) bool { return !row.batches })
			if !all {
				if !h.batchTooLong() {
					break
				}
				h.replaced = h.measured
			}
		}
		h.size = size
		lockBatches.set(h.service, size)
		for _, row := range rows {
			// Each run makes a document of its own, named by the run.
			for run := index*repeats + 1; run <= (index+1)*repeats; run++ {
				if !t.Run(fmt.Sprintf("%s run %d", row.name, run), func(t *testing.T) { row.run(h, t, run) }) {
					h.broken = append(h.broken, fmt.Sprintf("%s run %d: its own subtest failed", row.name, run))
				}
			}
		}
	}
	h.conclude(t)
}

// lockBatchSizes are the sizes of a batch that the rows run with, in their order. Where all is false, the rows that
// write batches take the next size only while a batch holds the lock for too long, and the last size gives the result.
type lockBatchSizes struct {
	sizes func(t *testing.T) (sizes []int, all bool)
	set   func(service *Service, size int)
}

// A pass that writes no batches has one run, of no size.
var lockBatches = lockBatchSizes{
	sizes: func(*testing.T) ([]int, bool) { return []int{0}, true },
	set:   func(*Service, int) {},
}

// stepsStopped counts the steps of a service that ended at the limit of their hold. A server without that limit
// stops none.
var stepsStopped = func(*testing.T, *Service) (count func() int) { return func() int { return 0 } }

func lockHoldsAsked(t *testing.T) (copies int, rows []lockRow, repeats int) {
	t.Helper()
	asked, set := os.LookupEnv("LOCK_HOLDS_COPIES")
	_, filled := os.LookupEnv("LOCK_HOLDS_DATABASE")
	if !set && !filled {
		t.Skip("LOCK_HOLDS_COPIES is not set: this measurement runs by hand, on a server of its own")
	}
	atLeastOne := func(name, value string) int {
		number, err := strconv.Atoi(value)
		if err != nil || number < 1 {
			t.Fatalf("%s=%q, want a whole number of 1 or more", name, value)
		}
		return number
	}
	repeats = lockHoldRepeats
	if !filled {
		copies = atLeastOne("LOCK_HOLDS_COPIES", asked)
	}
	if value, set := os.LookupEnv("LOCK_HOLDS_REPEAT"); set {
		repeats = atLeastOne("LOCK_HOLDS_REPEAT", value)
	}
	if value, set := os.LookupEnv("LOCK_HOLDS_PLAN_TASKS"); set {
		lockHoldPlanTasks = atLeastOne("LOCK_HOLDS_PLAN_TASKS", value)
	}
	names := strings.FieldsFunc(os.Getenv("LOCK_HOLDS_ROWS"), func(r rune) bool { return r == ' ' || r == ',' })
	known := make([]string, len(lockRows))
	for index, row := range lockRows {
		known[index] = row.name
		if slices.Contains(names, row.name) || len(names) == 0 && !row.probe {
			rows = append(rows, row)
		}
	}
	for _, name := range names {
		if !slices.Contains(known, name) {
			t.Fatalf("LOCK_HOLDS_ROWS names %q, which is none of %s", name, strings.Join(known, " "))
		}
	}
	return copies, rows, repeats
}

type lockHolds struct {
	database *store.Store
	service  *Service
	lockKey  int32

	deadlocksCounted int64
	stopped          func() int

	size     int
	broken   []string
	measured []*lockMeasurement
	// replaced are the measurements of sizes that the test left for a smaller one.
	replaced []*lockMeasurement
}

func (h *lockHolds) batchTooLong() bool {
	return slices.ContainsFunc(h.measured, func(made *lockMeasurement) bool {
		return made.size == h.size && made.batches() && made.longest().Held() > made.limit
	})
}

type lockMeasurement struct {
	row   string
	run   int
	size  int
	what  string
	limit time.Duration

	ended        bool
	took         time.Duration
	holds, edits []storetest.AdvisoryHold
	writer       []madeEdit
	deadlocks    int64
	stopped      int
	index        string
}

func (m *lockMeasurement) longest() storetest.AdvisoryHold {
	if len(m.holds) == 0 {
		return storetest.AdvisoryHold{}
	}
	return slices.MaxFunc(m.holds, func(a, b storetest.AdvisoryHold) int { return cmp.Compare(a.Held(), b.Held()) })
}

func (m *lockMeasurement) name() string {
	name := fmt.Sprintf("%s run %d, %s", m.row, m.run, m.what)
	if m.size > 0 {
		name += fmt.Sprintf(", in batches of %d", m.size)
	}
	return name
}

func (m *lockMeasurement) batches() bool {
	return slices.ContainsFunc(lockRows, func(row lockRow) bool { return row.name == m.row && row.batches })
}

func (m *lockMeasurement) faults() []string {
	var faults []string
	if !m.ended {
		faults = append(faults, "it did not end")
	}
	if longest := m.longest().Held(); m.limit > 0 && longest > m.limit {
		faults = append(faults, fmt.Sprintf("it held the lock for %s, over %s", rounded(longest), m.limit))
	}
	if m.deadlocks > 0 {
		faults = append(faults, fmt.Sprintf("Postgres reported %d deadlocks", m.deadlocks))
	}
	if m.stopped > 0 {
		faults = append(faults, fmt.Sprintf("%d of its steps ended at the limit of their hold", m.stopped))
	}
	if m.index != "" && m.index != indexEqual {
		faults = append(faults, "it left another index than a pass alone: "+m.index)
	}
	return faults
}

func rounded(d time.Duration) time.Duration { return d.Round(time.Millisecond) }

func say(format string, args ...any) { fmt.Fprintf(os.Stdout, "LOCK "+format+"\n", args...) }

func openLockHolds(t *testing.T, copies int, rows []lockRow) *lockHolds {
	t.Helper()
	h := &lockHolds{database: storetest.Open(t)}
	if copies == 0 {
		h.database = storetest.Reopened(t, h.database, func(config *pgxpool.Config) { config.ConnConfig.Database = os.Getenv("LOCK_HOLDS_DATABASE") })
	}
	h.service = blockIndexServiceOn(t, storetest.SecondProcess(t, h.database))
	h.stopped = stepsStopped(t, h.service)
	if err := h.database.Pool.QueryRow(context.Background(), `select hashtext($1)`,
		store.IssueOwner(lockHoldsIssue).LockKey()).Scan(&h.lockKey); err != nil {
		t.Fatalf("read the key of the lock of %s: %v", lockHoldsIssue, err)
	}
	cited := 0
	for _, row := range rows {
		cited = max(cited, row.cites)
	}
	if cited > 0 {
		h.replica(t, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'CORE-' || n, 'CORE', n, 'Cited ' || n, '{"kind":"user","id":"alice"}', 'W' || lpad(n::text, 8, '0')
			from generate_series($1::int, $2::int) n`, firstCitedIssue, firstCitedIssue+cited-1)
	}
	h.quiet(t, h.service)
	if copies > 0 {
		h.fill(t, copies)
	}
	h.deadlocksCounted = h.deadlocks(t)
	return h
}

func (h *lockHolds) conclude(t *testing.T) {
	t.Helper()
	testwait.Span(t, statsReportIdle, "a deadlock counted by a backend that has gone idle shows only once that backend reports")
	faults := slices.Clone(h.broken)
	for _, made := range h.measured {
		if made.batches() && slices.Contains(h.replaced, made) {
			continue
		}
		for _, fault := range made.faults() {
			faults = append(faults, made.name()+": "+fault)
		}
	}
	if late := h.deadlocks(t) - h.deadlocksCounted; late > 0 {
		faults = append(faults, fmt.Sprintf("Postgres reported %d more deadlocks after the row that met them had ended", late))
	}
	h.facts(t)
	for _, made := range h.measured {
		say("RESULT %s: ended %t in %s, longest hold %s of %d, deadlocks %d, index %s", made.name(), made.ended, rounded(made.took),
			rounded(made.longest().Held()), len(made.holds), made.deadlocks, cmp.Or(made.index, "not compared"))
	}
	if len(faults) > 0 {
		t.Errorf("%d faults:\n%s", len(faults), strings.Join(faults, "\n"))
	}
}

func (h *lockHolds) deadlocks(t *testing.T) int64 {
	t.Helper()
	var count int64
	if err := h.database.Pool.QueryRow(context.Background(),
		`select deadlocks from pg_stat_database where datname = current_database()`).Scan(&count); err != nil {
		t.Fatalf("read the count of deadlocks: %v", err)
	}
	return count
}

var filledTables = []string{"graph_nodes", "document_blocks", "document_block_texts", "graph_tuples"}

func (h *lockHolds) facts(t *testing.T) {
	t.Helper()
	processor := "unknown"
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		if _, after, found := strings.Cut(string(info), "model name"); found {
			processor, _, _ = strings.Cut(strings.TrimLeft(after, "\t :"), "\n")
		}
	}
	say("PROCESSOR %s, GOMAXPROCS %d", processor, runtime.GOMAXPROCS(0))
	ctx := context.Background()
	for _, setting := range []string{"server_version", "fsync", "synchronous_commit", "full_page_writes", "shared_buffers"} {
		var value string
		if err := h.database.Pool.QueryRow(ctx, `select current_setting($1)`, setting).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", setting, err)
		}
		say("SETTING %s=%s", setting, value)
	}
	for _, table := range filledTables {
		var rows, size, placed int64
		inProject := `0`
		if strings.HasPrefix(table, "document_block") {
			inProject = `count(project_key)`
		}
		if err := storetest.WithoutStatementTimeout(ctx, h.database.Pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select count(*), pg_total_relation_size('public.`+table+`'), `+inProject+` from `+table).Scan(&rows, &size, &placed)
		}); err != nil {
			t.Fatalf("read the size of %s: %v", table, err)
		}
		say("TABLE %s: %d rows, %d of them with a project_key, %d bytes (%d MiB) with its indexes", table, rows, placed, size, size>>20)
	}
}

func (h *lockHolds) replica(t *testing.T, statement string, args ...any) {
	t.Helper()
	storetest.PastTheTriggersWithoutTimeout(t, h.database, statement, args...)
}

// projectColumns are filled by a trigger at the next write of a row. The rows that stood before the trigger came
// hold none until then, so a write of one does more.
var projectColumns = []string{"project_key", "owner", "parties"}

// noProject leaves the project columns out of a copy.
func noProject(values map[string]string) map[string]string {
	for _, column := range projectColumns {
		values[column] = ""
	}
	return values
}

const (
	fillSlug   = "filled"
	fillBlocks = 2100
	fillStep   = 100
)

func (h *lockHolds) fill(t *testing.T, copies int) {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	document := h.indexed(t, h.service, fillSlug, paragraphs(fillBlocks, func(index int) string { return fmt.Sprintf("Fill-%05d stands here", index) }))
	address := lockHoldsIssue + "/" + fillSlug
	copied := func(column string) string {
		return `replace(s.` + column + `, '` + address + `', 'FILL-' || c || '/spec')`
	}
	const copiedID = `md5('fill-' || c)::uuid`
	templates := map[string]struct {
		where  string
		values map[string]string
	}{
		"graph_nodes":          {blockNodesOf, map[string]string{"id": copied("id")}},
		"document_blocks":      {`artifact_id = $1::uuid`, noProject(map[string]string{"artifact_id": copiedID, "node_id": copied("node_id"), "node_address": copied("node_address")})},
		"document_block_texts": {`artifact_id = $1::uuid`, noProject(map[string]string{"artifact_id": copiedID})},
		"graph_tuples":         {blockTuplesOf, map[string]string{"seq": "", "from_id": copied("from_id"), "to_id": copied("to_id")}},
	}
	for _, table := range filledTables {
		template := templates[table]
		h.replica(t, `create table lock_holds_fill_`+table+` as select * from `+table+` where false`)
		h.replica(t, `insert into lock_holds_fill_`+table+` select * from `+table+` where `+template.where, document)
	}
	say("FILL one document of %d blocks: indexed in %s", fillBlocks, rounded(time.Since(started)))
	for _, table := range filledTables {
		resumeTriggers := h.pauseTriggers(t, table)
		indexes := h.dropSecondaryIndexes(t, table)
		into, values := writableColumns(t, h.database, table), []string{}
		into = slices.DeleteFunc(into, func(column string) bool {
			value, replaced := templates[table].values[column]
			return replaced && value == ""
		})
		for _, column := range into {
			values = append(values, cmp.Or(templates[table].values[column], "s."+column))
		}
		filling := time.Now()
		for from := 1; from <= copies; from += fillStep {
			if err := storetest.WithoutStatementTimeout(ctx, h.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica; set local synchronous_commit = off`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into `+table+` (`+strings.Join(into, ", ")+`) select `+strings.Join(values, ", ")+
					` from generate_series($1::int, $2::int) c cross join lock_holds_fill_`+table+` s`, from, min(copies, from+fillStep-1))
				return err
			}); err != nil {
				t.Fatalf("fill %s: %v", table, err)
			}
		}
		say("FILL %s with %d copies: %s", table, copies, rounded(time.Since(filling)))
		for _, index := range indexes {
			building := time.Now()
			if err := storetest.WithoutStatementTimeout(ctx, h.database.Pool, func(tx pgx.Tx) error {
				// A parallel build shares its memory through /dev/shm, which a container keeps small.
				if _, err := tx.Exec(ctx, `set local max_parallel_maintenance_workers = 0; set local maintenance_work_mem = '1GB'; set local synchronous_commit = off`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, index.definition)
				return err
			}); err != nil {
				t.Fatalf("build %s again: %v", index.name, err)
			}
			say("FILL %s, index %s: %s", table, index.name, rounded(time.Since(building)))
		}
		resumeTriggers()
	}
	vacuuming := time.Now()
	conn, err := h.database.Pool.Dedicated(ctx, "lock-holds-vacuum")
	if err != nil {
		t.Fatalf("connect for the vacuum: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, statement := range []string{`set statement_timeout = 0`, `vacuum (analyze, parallel 0)`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	say("FILL vacuum analyze: %s; the whole fill: %s", rounded(time.Since(vacuuming)), rounded(time.Since(started)))
	h.facts(t)
}

// These tables have triggers that fire for a replica too. For each copy they would queue work of the kept backlink
// counts, and a database whose worker keeps up holds no such queue.
func (h *lockHolds) pauseTriggers(t *testing.T, table string) (resume func()) {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(), `
		select tgname::text from pg_trigger
		where tgrelid = $1::text::regclass and tgenabled = 'A' and not tgisinternal
		order by tgname`, "public."+table)
	if err != nil {
		t.Fatalf("list the triggers of %s: %v", table, err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the triggers of %s: %v", table, err)
	}
	set := func(state string) {
		t.Helper()
		for _, trigger := range triggers {
			h.replica(t, `alter table public.`+table+` `+state+` trigger `+pgx.Identifier{trigger}.Sanitize())
		}
	}
	set("disable")
	return func() { set("enable always") }
}

type secondaryIndex struct{ name, definition string }

func (h *lockHolds) dropSecondaryIndexes(t *testing.T, table string) []secondaryIndex {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(), `
		select c.relname::text, pg_get_indexdef(i.indexrelid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = $1::text::regclass and not exists (select from pg_constraint k where k.conindid = i.indexrelid)
		order by c.relname`, "public."+table)
	if err != nil {
		t.Fatalf("list the indexes of %s: %v", table, err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (secondaryIndex, error) {
		var index secondaryIndex
		return index, row.Scan(&index.name, &index.definition)
	})
	if err != nil {
		t.Fatalf("list the indexes of %s: %v", table, err)
	}
	for _, index := range indexes {
		h.replica(t, `drop index public.`+pgx.Identifier{index.name}.Sanitize())
	}
	return indexes
}

type besides func(stop <-chan struct{}) []madeEdit

type madeEdit struct {
	in       editTransaction
	from, to time.Time
	err      error
}

// editTransaction names the transaction of an edit as pg_stat_activity shows it.
type editTransaction struct {
	backend uint32
	began   time.Time
}

func (h *lockHolds) measure(t *testing.T, made lockMeasurement, within time.Duration, beside besides, step func(ctx context.Context) (time.Time, error)) *lockMeasurement {
	t.Helper()
	made.size = h.size
	runtime.GC()
	holds := storetest.SampleAdvisoryHoldsEvery(t, h.database.Pool, lockHoldsReadEvery, store.OwnerLockNamespace, h.lockKey)
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	stop, stopped := make(chan struct{}), make(chan []madeEdit, 1)
	stoppedBefore := h.stopped()
	started := time.Now()
	go func() {
		if beside == nil {
			stopped <- nil
			return
		}
		stopped <- beside(stop)
	}()
	ended, err := step(ctx)
	close(stop)
	made.writer = <-stopped
	made.ended, made.took = !ended.IsZero(), time.Since(started)
	if made.ended {
		made.took = ended.Sub(started)
	}
	for _, hold := range holds() {
		if slices.ContainsFunc(made.writer, func(edit madeEdit) bool {
			return edit.in.backend == hold.PID && edit.in.began.Equal(hold.XactStart)
		}) {
			made.edits = append(made.edits, hold)
			continue
		}
		made.holds = append(made.holds, hold)
	}
	testwait.Span(t, statsReportBusy, "a backend that is at work reports its counts at most once a second")
	counted := h.deadlocks(t)
	made.deadlocks, h.deadlocksCounted = counted-h.deadlocksCounted, counted
	made.stopped = h.stopped() - stoppedBefore
	h.measured = append(h.measured, &made)
	made.print()
	if err != nil {
		t.Errorf("%s: %v", made.name(), err)
	}
	return &made
}

func (m *lockMeasurement) print() {
	say("ROW %s: ended %t in %s, %d holds of the server, %d stopped at the limit, deadlocks %d, the lock table read every %s", m.name(), m.ended,
		rounded(m.took), len(m.holds), m.stopped, m.deadlocks, lockHoldsReadEvery)
	for index, hold := range m.holds {
		say("HOLD %s, %d: %s, its last statement %.120q", m.name(), index+1, rounded(hold.Held()), squeeze(hold.Query))
	}
	for index, hold := range m.holds {
		if hold.Held() < 1500*time.Millisecond {
			continue
		}
		for _, part := range hold.LargestParts(40) {
			say("SPENT hold %d of %d, held %s: %s between=%t %.200q", index+1, len(m.holds), rounded(hold.Held()), rounded(hold.Took(part)), part.Between, squeeze(part.Statement))
		}
	}
	hold := m.longest()
	for _, part := range hold.LargestParts(3) {
		spent := "in"
		if part.Between {
			spent = "in Dispatch after"
		}
		say("PART %s, of the longest hold: %s %s %.160q", m.name(), rounded(hold.Took(part)), spent, squeeze(part.Statement))
	}
	if len(m.writer) == 0 {
		return
	}
	var failed int
	var first error
	var longest time.Duration
	for _, edit := range m.writer {
		if edit.err != nil {
			failed, first = failed+1, cmp.Or(first, edit.err)
		}
		longest = max(longest, edit.to.Sub(edit.from))
	}
	var held time.Duration
	for _, hold := range m.edits {
		held = max(held, hold.Held())
	}
	say("WRITER %s: %d edits, %d failed (first: %v), the longest took %s, its longest hold %s", m.name(), len(m.writer), failed, first, rounded(longest), rounded(held))
}

func (h *lockHolds) tick(ctx context.Context, service *Service, waits bool, done func(context.Context, BlockIndexTick) (bool, error)) error {
	var cursors BlockIndexCursors
	liveAhead := liveAheadDocuments{}
	for {
		tick, err := service.ReconcileBlockIndex(ctx, cursors, liveAhead)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			say("TICK failed, and the loop goes on: %v", err)
		}
		cursors = tick.Cursor
		if finished, err := done(ctx, tick); err != nil || finished {
			return err
		}
		wait := time.Duration(0)
		if waits || err != nil {
			wait = BlockIndexReconcileInterval
			if tick.Full {
				wait = blockIndexStep
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// A process's first ticks also write the nodes of every row that has none, which is no part of a row's time.
func (h *lockHolds) quiet(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), lockHoldStop)
	defer cancel()
	if err := h.tick(ctx, service, false, func(_ context.Context, tick BlockIndexTick) (bool, error) { return !tick.Full, nil }); err != nil {
		t.Fatalf("run the block index until it owes nothing: %v", err)
	}
}

func (h *lockHolds) indexedSince(ctx context.Context, document string, version int) (bool, error) {
	var indexed bool
	if err := h.database.Pool.QueryRow(ctx,
		`select exists (select from document_indexed_versions where artifact_id = $1::uuid and version >= $2)`, document, version).Scan(&indexed); err != nil {
		return false, fmt.Errorf("read the indexed versions: %w", err)
	}
	return indexed, nil
}

func (h *lockHolds) newest(t *testing.T, document string) int {
	t.Helper()
	var version int
	if err := h.database.Pool.QueryRow(context.Background(),
		`select max(number) from artifact_versions where artifact_id = $1::uuid`, document).Scan(&version); err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	return version
}

func (h *lockHolds) settled(document string) func(context.Context, BlockIndexTick) (bool, error) {
	return func(ctx context.Context, _ BlockIndexTick) (bool, error) {
		var settled bool
		if err := h.database.Pool.QueryRow(ctx, `
			select coalesce(b.version, 0) = (select max(v.number) from artifact_versions v where v.artifact_id = b.artifact_id) and b.windows_owed_at is null
			from document_block_versions b where b.artifact_id = $1::uuid`, document).Scan(&settled); err != nil {
			return false, fmt.Errorf("read what the document owes: %w", err)
		}
		return settled, nil
	}
}

// A pass ends with its last write, which can come while the tick that made it still works on.
func (h *lockHolds) pass(service *Service, document string, version int) func(ctx context.Context) (time.Time, error) {
	return func(ctx context.Context) (time.Time, error) {
		watching, stopWatching := context.WithCancel(ctx)
		defer stopWatching()
		seen := make(chan time.Time, 1)
		go func() {
			defer close(seen)
			for {
				if indexed, err := h.indexedSince(watching, document, version); err == nil && indexed {
					seen <- time.Now()
					return
				}
				select {
				case <-watching.Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
		err := h.tick(ctx, service, true, func(ctx context.Context, _ BlockIndexTick) (bool, error) {
			return h.indexedSince(ctx, document, version)
		})
		if err != nil {
			stopWatching()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = nil
		}
		return <-seen, err
	}
}

func (h *lockHolds) catchUp(t *testing.T, service *Service, document string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), lockHoldStop)
	defer cancel()
	if err := h.tick(ctx, service, false, h.settled(document)); err != nil {
		t.Fatalf("index the document outside the measurement: %v", err)
	}
}

// A document that still owed its index would take the time of a later row's ticks.
func (h *lockHolds) forget(t *testing.T, document string) {
	t.Helper()
	h.replica(t, `delete from document_block_versions where artifact_id = $1::uuid`, document)
	h.replica(t, `delete from document_edit_notices where artifact_id = $1::uuid`, document)
	h.replica(t, `delete from doc_settlements_pending where artifact_id = $1::uuid`, document)
}

func (h *lockHolds) written(t *testing.T, service *Service, slug, markdown string) string {
	t.Helper()
	if size := pmdoc.MeasureDocument(markdown); size.TooHeavy() || size.Bytes > pmdoc.MaxDocumentBytes {
		t.Fatalf("%s is no document that an upload can make: %+v", slug, size)
	}
	document := writeDocumentThroughTheRequestPath(t, service, h.database, slug, markdown)
	settle(t, h.database, document)
	return document
}

func (h *lockHolds) indexed(t *testing.T, service *Service, slug, markdown string) string {
	t.Helper()
	document := h.written(t, service, slug, markdown)
	h.catchUp(t, service, document)
	for _, table := range []string{"document_blocks", "document_block_texts"} {
		h.replica(t, `update `+table+` set `+strings.Join(projectColumns, " = null, ")+` = null where artifact_id = $1::uuid`, document)
	}
	return document
}

var lockHoldsPerson = model.Actor{Kind: "user", ID: "alice"}

func (h *lockHolds) settledAsPage(t *testing.T, service *Service, document string, change func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	before := h.newest(t, document)
	h.changedAsPage(t, service, document, change)
	settleNow(service, document)
	h.requireSettled(t, service, document, before)
}

func (h *lockHolds) changedAsPage(t *testing.T, service *Service, document string, change func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), document); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	connection := service.nextConnection.Add(1)
	service.addConnection(document, connection, lockHoldsPerson)
	editLiveTree(t, service, document, change)
	service.removeConnection(document, connection)
	waitForLandedAppends(t, service, document)
}

func (h *lockHolds) requireSettled(t *testing.T, service *Service, document string, before int) {
	t.Helper()
	if err := service.roomFailure(document); err != nil {
		t.Fatalf("the settlement failed the document's room: %v", err)
	}
	if after := h.newest(t, document); after != before+1 {
		t.Fatalf("the settlement left version %d after version %d", after, before)
	}
}

func parsedBlocks(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the changed document: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree.Children
}

func replacedBy(blocks []*pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = blocks
		return tree
	}
}

func paragraphs(count int, text func(index int) string) string {
	var markdown strings.Builder
	for index := range count {
		markdown.WriteString(text(index) + "\n\n")
	}
	return markdown.String()
}

func most(limit int, markdown func(count int) string) int {
	low, high := 0, limit
	for low < high {
		middle := (low + high + 1) / 2
		if size := pmdoc.MeasureDocument(markdown(middle)); size.TooHeavy() || size.Bytes > pmdoc.MaxDocumentBytes {
			high = middle - 1
		} else {
			low = middle
		}
	}
	return low
}

func titled(title, body string) string { return "---\ntitle: " + title + "\n---\n\n" + body }

// No block weighs less than a thematic break, so no document has more blocks.
func breaks(title string) string {
	return titled(title, strings.Repeat("---\n\n", pmdoc.MaxDocumentElements/3))
}

// No word here opens as an address does, "http" or "www", since the parser splits the text there and the paragraph
// weighs more.
func citing(word string) func(index int) string {
	return func(index int) string {
		return fmt.Sprintf("%s-%05d cites CORE-%d too", word, index, firstCitedIssue+index)
	}
}

func citingParagraphs(word string) string {
	return paragraphs(most(mostCitingBlocks, func(count int) string { return paragraphs(count, citing(word)) }), citing(word))
}

func planTasksCounted() string { return fmt.Sprintf("%d plan tasks", lockHoldPlanTasks) }

func planTasks(prefix string, text func(index int) string) string {
	return paragraphs(lockHoldPlanTasks, func(index int) string {
		return fmt.Sprintf(":::plan_task{#%s%05d}\n%s\n:::", prefix, index, text(index))
	})
}

func citingPlanTasks(prefix string) string {
	return planTasks(prefix, func(index int) string { return fmt.Sprintf("Task %d serves %s.", index, lockHoldsCited) })
}

func planTasksAndParagraphs(prefix, word string) string {
	tasks := citingPlanTasks(prefix)
	text := func(index int) string { return fmt.Sprintf("%s-%05d cites %s too", word, index, lockHoldsCited) }
	// The heading that P2 adds must still fit.
	document := func(count int) string { return "# Room\n\n" + tasks + paragraphs(count, text) }
	return tasks + paragraphs(most(mostCitingBlocks, document), text)
}

func (h *lockHolds) everyBlockNew(t *testing.T, run int) {
	document := h.written(t, h.service, fmt.Sprintf("breaks-%d", run), breaks("first"))
	h.passAlone(t, h.service, lockMeasurement{row: "1a", run: run, what: "every block new", limit: lockHoldLimit}, document)
}

func (h *lockHolds) everyBlockReplaced(t *testing.T, run int) {
	document := h.indexed(t, h.service, fmt.Sprintf("breaks-replaced-%d", run), breaks("first"))
	h.settledAsPage(t, h.service, document, replacedBy(parsedBlocks(t, breaks("second"))))
	h.passAlone(t, h.service, lockMeasurement{row: "1b", run: run, what: "every block replaced", limit: lockHoldLimit}, document)
}

func (h *lockHolds) everyCitingBlockReplaced(t *testing.T, run int) {
	document := h.citingReplaced(t, h.service, fmt.Sprintf("citing-replaced-%d", run))
	h.passAlone(t, h.service, lockMeasurement{row: "1c", run: run, what: "every block replaced, each citing its own issue", limit: lockHoldLimit}, document)
}

func (h *lockHolds) everyPlanTaskAndBlockReplaced(t *testing.T, run int) {
	document := h.indexed(t, h.service, fmt.Sprintf("tasks-replaced-%d", run), planTasksAndParagraphs("t", "Old"))
	h.settledAsPage(t, h.service, document, replacedBy(parsedBlocks(t, planTasksAndParagraphs("n", "New"))))
	h.passAlone(t, h.service, lockMeasurement{row: "1d", run: run, what: planTasksCounted() + " and the rest replaced, all citing one issue", limit: lockHoldLimit}, document)
}

func (h *lockHolds) passAlone(t *testing.T, service *Service, made lockMeasurement, document string) *lockMeasurement {
	t.Helper()
	version := h.newest(t, document)
	measured := h.measure(t, made, lockHoldStop, nil, h.pass(service, document, version))
	h.forget(t, document)
	return measured
}

func (h *lockHolds) citingReplaced(t *testing.T, service *Service, slug string) string {
	t.Helper()
	document := h.indexed(t, service, slug, citingParagraphs("Old"))
	h.settledAsPage(t, service, document, replacedBy(parsedBlocks(t, citingParagraphs("New"))))
	return document
}

const (
	editPairs = 200
	editLines = 400
	// Between the two edits of a pair a pass in batches can record the text that the second one takes away.
	editPairLag = 5
)

func pairText(member string, pair int) string {
	return fmt.Sprintf("Pair-%03d of side %s", pair, member)
}

func lineText(line, generation int) string {
	return fmt.Sprintf("Line-%03d at edit %d.", line, generation)
}

func editableBreaks() string {
	text := func(breaks int) string {
		var body strings.Builder
		body.WriteString(titled("edited", ""))
		between := breaks / (editPairs + editLines)
		for index := range editPairs + editLines {
			if index < editPairs {
				body.WriteString(pairText("A", index) + "\n\n" + pairText("B", index) + "\n\nThe same line.\n\n")
			} else {
				body.WriteString(lineText(index-editPairs, 0) + "\n\n")
			}
			body.WriteString(strings.Repeat("---\n\n", between))
		}
		body.WriteString(strings.Repeat("---\n\n", breaks-between*(editPairs+editLines)))
		return body.String()
	}
	return text(most(pmdoc.MaxDocumentElements/3, text))
}

type nextEdit func(step int) (find, with string)

func pairedEdits() nextEdit {
	generations := make([]int, editLines)
	return func(step int) (string, string) {
		if pair := step / 2; step%2 == 0 && pair < editPairs {
			return pairText("A", pair), fmt.Sprintf("Pair-%03d takes a text of its own.", pair)
		}
		if pair := step/2 - editPairLag; step%2 == 1 && pair >= 0 && pair < editPairs {
			return fmt.Sprintf("Pair-%03d takes a text of its own.", pair), pairText("B", pair)
		}
		line := step % editLines
		generations[line]++
		return lineText(line, generations[line]-1), lineText(line, generations[line])
	}
}

func citingEdits(word string) nextEdit {
	generations := map[int]int{}
	return func(step int) (string, string) {
		index := step * 7 % 5000
		before := fmt.Sprintf("%s-%05d cites", word, index)
		if generation := generations[index]; generation > 0 {
			before = fmt.Sprintf("%s-%05d edit %d cites", word, index, generation)
		}
		generations[index]++
		return before, fmt.Sprintf("%s-%05d edit %d cites", word, index, generations[index])
	}
}

type storeVersion func(ctx context.Context, service *Service, tx pgx.Tx, document string) (versionWriteResult, error)

func storedByAgent(ctx context.Context, service *Service, _ pgx.Tx, document string) (versionWriteResult, error) {
	stored, err := service.SnapshotVersion(ctx, document, lockHoldsAgent)
	return versionWriteResult{version: stored.Version, changes: stored.Changes, blocks: stored.Blocks}, err
}

func (h *lockHolds) writer(service *Service, document string, pause time.Duration, next nextEdit, stores storeVersion) besides {
	return func(stop <-chan struct{}) []madeEdit {
		var made []madeEdit
		for step := 0; ; step++ {
			select {
			case <-stop:
				return made
			default:
			}
			edit := madeEdit{from: time.Now()}
			find, with := next(step)
			edit.in, edit.err = commitAgentEdit(service, document, model.EditOp{Op: "replace", Find: find, With: with}, stores)
			edit.to = time.Now()
			made = append(made, edit)
			if edit.err != nil {
				return made
			}
			if rest := pause - edit.to.Sub(edit.from); rest > 0 {
				select {
				case <-stop:
					return made
				case <-time.After(rest):
				}
			}
		}
	}
}

var lockHoldsAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func commitAgentEdit(service *Service, document string, op model.EditOp, stores storeVersion) (in editTransaction, err error) {
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return in, fmt.Errorf("begin the edit: %w", err)
	}
	defer tx.Rollback(ctx)
	in.backend = storetest.ConnOf(tx).PgConn().PID()
	if err := tx.QueryRow(ctx, `select transaction_timestamp()`).Scan(&in.began); err != nil {
		return in, fmt.Errorf("read when the edit began: %w", err)
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(lockHoldsIssue)); err != nil {
		return in, err
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, document, []model.EditOp{op}, lockHoldsAgent, nil); err != nil {
		return in, fmt.Errorf("edit the document: %w", err)
	}
	stored, err := stores(joined, service, tx, document)
	if err != nil {
		return in, fmt.Errorf("store the edit's version: %w", err)
	}
	payload, err := json.Marshal(ArtifactVersionEventPayload(document, "notes.md", stored.version, nil, stored.changes))
	if err != nil {
		return in, fmt.Errorf("encode the event of the edit's version: %w", err)
	}
	event, err := documentEvent(ctx, tx, "artifact.version", payload)
	if err != nil {
		return in, err
	}
	if err := causeInWritePhase(joined, tx, stored.blocks, event); err != nil {
		return in, fmt.Errorf("state what the edit's version wrote: %w", err)
	}
	if err := write(joined, tx, func(b *store.WriteBatch) error {
		refs.QueueStamp(b, "artifact", document)
		return nil
	}); err != nil {
		return in, fmt.Errorf("stamp the links of the edit's version: %w", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		return in, fmt.Errorf("commit the edit: %w", err)
	}
	return in, nil
}

const editPause = 2 * time.Second

func (h *lockHolds) newBlocksBesideAnAgent(t *testing.T, run int) {
	document := h.written(t, h.service, fmt.Sprintf("edited-%d", run), editableBreaks())
	h.passBesideAWriter(t, lockMeasurement{row: "2a", run: run, what: "every block new, beside an agent's edit every 2 s", limit: lockHoldLimit},
		document, 2*time.Minute, editPause, pairedEdits(), storedByAgent)
}

func (h *lockHolds) newBlocksBesideAWriterThatNeverPauses(t *testing.T, run int) {
	document := h.written(t, h.service, fmt.Sprintf("hammered-%d", run), editableBreaks())
	h.passBesideAWriter(t, lockMeasurement{row: "2b", run: run, what: "every block new, beside a writer that never pauses", limit: lockHoldLimit},
		document, 5*time.Minute, 0, pairedEdits(), storedByAgent)
}

func (h *lockHolds) citingBlocksBesideAnAgent(t *testing.T, run int) {
	document := h.citingReplaced(t, h.service, fmt.Sprintf("citing-edited-%d", run))
	h.passBesideAWriter(t, lockMeasurement{row: "2c", run: run, what: "every block replaced, each citing its own issue, beside an agent's edit every 2 s", limit: lockHoldLimit},
		document, 2*time.Minute, editPause, citingEdits("New"), storedByAgent)
}

// The pass alone begins with the index that the measured one began with: what an index held before decides which
// rows a pass writes.
func (h *lockHolds) passBesideAWriter(t *testing.T, made lockMeasurement, document string, within, pause time.Duration, next nextEdit, stores storeVersion) {
	t.Helper()
	version := h.newest(t, document)
	h.keepIndex(t, document, "before")
	measured := h.measure(t, made, within, h.writer(h.service, document, pause, next, stores), h.pass(h.service, document, version))
	for _, edit := range measured.writer {
		if edit.err != nil {
			t.Errorf("%s: the writer stopped at an edit that failed: %v", measured.name(), edit.err)
		}
	}
	if measured.ended {
		h.catchUp(t, h.service, document)
		h.keepIndex(t, document, "after")
		h.restoreIndex(t, document, "before")
		h.catchUp(t, h.service, document)
		h.keepIndex(t, document, "alone")
		measured.index = compareIndexes(t, h.database, "after", "alone", false)
		say("INDEX %s: %s", measured.name(), measured.index)
	}
	h.forget(t, document)
}

var windowRows = []keptRows{
	{"embeddings", `kind = '` + refs.DocumentWindowKind + `' and split_part(id, '#', 1) = $1::uuid::text and kind in ` + refs.WindowKinds},
	{"embedding_queue", `kind = '` + refs.DocumentWindowKind + `' and split_part(id, '#', 1) = $1::uuid::text`},
	{"embedding_window_states", `kind = '` + refs.DocumentWindowKind + `' and owner_key = $1::uuid::text`},
}

func (h *lockHolds) keepIndex(t *testing.T, document, name string) {
	t.Helper()
	keepRows(t, h.database, document, name, indexRows)
}

func (h *lockHolds) restoreIndex(t *testing.T, document, name string) {
	t.Helper()
	restoreRows(t, h.database, document, name, indexRows)
}

const (
	askedBlocks    = 12000
	askedQuestions = 60
)

func (h *lockHolds) citingBlocksBesideSettlements(t *testing.T, run int) {
	question := func(index int) string { return fmt.Sprintf("q%dn%d", run, index) }
	document := h.written(t, h.service, fmt.Sprintf("asked-%d", run), paragraphs(askedBlocks, func(index int) string {
		if index%(askedBlocks/askedQuestions) == 0 {
			return fmt.Sprintf("Block-%05d cites %s and #%s too", index, lockHoldsCited, question(index/(askedBlocks/askedQuestions)))
		}
		return fmt.Sprintf("Block-%05d cites %s too", index, lockHoldsCited)
	}))
	version := h.newest(t, document)
	h.measure(t, lockMeasurement{row: "3", run: run, what: "12,000 blocks that cite an issue, beside settlements that ask about it", limit: lockHoldLimit}, lockHoldStop, nil,
		func(ctx context.Context) (time.Time, error) {
			type result struct {
				at  time.Time
				err error
			}
			passed := make(chan result, 1)
			go func() {
				at, err := h.pass(h.service, document, version)(ctx)
				passed <- result{at, err}
			}()
			stored := 0
			for index := range askedQuestions {
				select {
				case ended := <-passed:
					say("SETTLEMENTS 3 run %d: %d beside the pass, %d stored a version", run, index, stored)
					return ended.at, ended.err
				default:
				}
				asked := parsedBlocks(t, fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nDoes %s wait for this?\n:::\n", question(index), lockHoldsCited))
				h.changedAsPage(t, h.service, document, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children = append(tree.Children, asked...)
					return tree
				})
				before := h.newest(t, document)
				settleNow(h.service, document)
				stored += h.newest(t, document) - before
			}
			say("SETTLEMENTS 3 run %d: %d beside the pass, %d stored a version", run, askedQuestions, stored)
			ended := <-passed
			return ended.at, ended.err
		})
	h.forget(t, document)
}

func (h *lockHolds) windowsOfEmptyHeadings(t *testing.T, run int) {
	generic := blockIndexProcess(t, storetest.Reopened(t, h.database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	}), "")
	h.quiet(t, generic)
	document := h.written(t, generic, fmt.Sprintf("headings-%d", run), strings.Repeat("#\n\n", pmdoc.MaxDocumentElements/3))
	keepRows(t, h.database, document, "none", windowRows)
	h.catchUp(t, generic, document)
	h.windows(t, generic, document, "none", lockMeasurement{row: "4", run: run, what: "the windows of 21,845 empty headings, none yet", limit: lockHoldLimit})
	keepRows(t, h.database, document, "standing", windowRows)
	h.settledAsPage(t, generic, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[len(tree.Children)/2].Children = []*pmdoc.Node{{Type: "text", Text: "Changed"}}
		return tree
	})
	h.catchUp(t, generic, document)
	h.windows(t, generic, document, "standing", lockMeasurement{row: "4", run: run, what: "the windows of 21,845 empty headings, one block changed", limit: lockHoldLimit})
	h.settledAsPage(t, generic, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	h.catchUp(t, generic, document)
	h.windows(t, generic, document, "standing", lockMeasurement{row: "4", run: run, what: "the windows of 21,845 empty headings, all but one deleted", limit: lockHoldLimit})
	h.forget(t, document)
}

// One tick writes a document's index and then its windows. Taking the windows back afterwards leaves the measured
// tick with the windows alone.
func (h *lockHolds) windows(t *testing.T, service *Service, document, before string, made lockMeasurement) {
	t.Helper()
	restoreRows(t, h.database, document, before, windowRows)
	h.replica(t, `update document_block_versions set windows_owed_at = now() where artifact_id = $1::uuid`, document)
	h.measure(t, made, lockHoldStop, nil, func(ctx context.Context) (time.Time, error) {
		switch err := h.tick(ctx, service, true, h.settled(document)); {
		case errors.Is(err, context.DeadlineExceeded):
			return time.Time{}, nil
		case err != nil:
			return time.Time{}, err
		}
		return time.Now(), nil
	})
}

func (h *lockHolds) settlementAndNotice(t *testing.T, run int) {
	document := h.indexed(t, h.service, fmt.Sprintf("settled-%d", run), citingParagraphs("Old"))
	before := h.newest(t, document)
	h.changedAsPage(t, h.service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		for index := 0; index < len(tree.Children); index += 2 {
			line := tree.Children[index].Children[0]
			line.Text = "Changed " + line.Text
		}
		return tree
	})
	h.measure(t, lockMeasurement{row: "5", run: run, what: "the settlement, every other line changed", limit: lockHoldLimit}, lockHoldStop, nil,
		func(context.Context) (time.Time, error) {
			settleNow(h.service, document)
			return time.Now(), nil
		})
	h.requireSettled(t, h.service, document, before)
	makeEditNoticeDue(t, h.database, document)
	h.measure(t, lockMeasurement{row: "5", run: run, what: "the notice of a person's edit, every other line changed", limit: lockHoldLimit}, lockHoldStop, nil,
		func(ctx context.Context) (time.Time, error) {
			sent, err := h.service.sendDueEditNotices(ctx)
			if err != nil || sent != 1 {
				return time.Time{}, fmt.Errorf("%d notices were sent, want 1: %v", sent, err)
			}
			return time.Now(), nil
		})
	h.forget(t, document)
}

func (h *lockHolds) moved(t *testing.T, service *Service, slug string) string {
	t.Helper()
	document := h.indexed(t, service, slug, planTasksAndParagraphs("t", "Old"))
	added := parsedBlocks(t, "# Room\n\n"+citingPlanTasks("n"))
	h.settledAsPage(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(added, tree.Children[lockHoldPlanTasks:]...)
		return tree
	})
	return document
}

func (h *lockHolds) everyBlockMoves(t *testing.T, run int) {
	document := h.moved(t, h.service, fmt.Sprintf("moved-%d", run))
	h.passAlone(t, h.service, lockMeasurement{row: "P2", run: run, what: "every block moved, " + planTasksCounted() + " replaced", limit: lockHoldLimit}, document)
}

func (h *lockHolds) everyBlockMovesBesideAWriterThatNeverPauses(t *testing.T, run int) {
	document := h.moved(t, h.service, fmt.Sprintf("moved-hammered-%d", run))
	version := h.newest(t, document)
	measured := h.measure(t, lockMeasurement{row: "P2w", run: run, what: "every block moved, " + planTasksCounted() + " replaced, beside a writer that never pauses", limit: lockHoldLimitBesideWriter},
		lockHoldStop, h.writer(h.service, document, 0, citingEdits("Old"), storedByAgent), h.pass(h.service, document, version))
	for _, edit := range measured.writer {
		if edit.err != nil {
			t.Errorf("%s: the writer stopped at an edit that failed: %v", measured.name(), edit.err)
		}
	}
	h.forget(t, document)
}

type statementTime struct {
	backend uint32
	at      time.Time
	took    time.Duration
	sql     string
}

type statementLog struct {
	mu      sync.Mutex
	entries []statementTime
}

var (
	statementDuration = regexp.MustCompile(`(?s)^duration: ([0-9.]+) ms  (?:parse|bind|execute|statement)(?: [^:]*)?: (.*)$`)
	spaces            = regexp.MustCompile(`\s+`)
)

func squeeze(sql string) string { return strings.TrimSpace(spaces.ReplaceAllString(sql, " ")) }

func (l *statementLog) notice(conn *pgconn.PgConn, notice *pgconn.Notice) {
	found := statementDuration.FindStringSubmatch(notice.Message)
	if found == nil {
		return
	}
	milliseconds, err := strconv.ParseFloat(found[1], 64)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, statementTime{
		backend: conn.PID(), at: time.Now(), took: time.Duration(milliseconds * float64(time.Millisecond)), sql: squeeze(found[2]),
	})
}

func (l *statementLog) clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = nil
}

func (l *statementLog) under(hold storetest.AdvisoryHold) []statementTime {
	l.mu.Lock()
	defer l.mu.Unlock()
	var open, nearest []statementTime
	locked := false
	var apart time.Duration
	for _, entry := range l.entries {
		if entry.backend != hold.PID {
			continue
		}
		if strings.Contains(entry.sql, "owner_lock(") {
			locked = true
			continue
		}
		if !locked {
			continue
		}
		open = append(open, entry)
		if strings.EqualFold(entry.sql, "commit") || strings.EqualFold(entry.sql, "rollback") {
			if distance := entry.at.Sub(hold.Last).Abs(); nearest == nil || distance < apart {
				nearest, apart = open, distance
			}
			locked, open = false, nil
		}
	}
	return nearest
}

// The server times each statement and reports it to the client. The client's own times are of no use here, because
// the server sends the results of a batch at the batch's end.
func (h *lockHolds) statementService(t *testing.T) (*Service, *statementLog) {
	t.Helper()
	log := &statementLog{}
	service := blockIndexProcess(t, storetest.Reopened(t, h.database, func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = log.notice
		maps.Copy(config.ConnConfig.RuntimeParams, map[string]string{
			"client_min_messages": "log", "log_min_duration_statement": "0", "log_parameter_max_length": "0",
		})
	}), "")
	h.quiet(t, service)
	return service, log
}

type statementClass string

const (
	planRead    statementClass = "read of the plan"
	splitWrite  statementClass = "write a batch can split"
	movedWrite  statementClass = "update of the moved blocks"
	lastWrite   statementClass = "write only the last batch makes"
	excerptTake statementClass = "excerpts of the references"
	eventRead   statementClass = "read of the version's event"
	commitTake  statementClass = "commit"
)

var writtenTable = regexp.MustCompile(`(for |do )?(?:insert into|update|delete from) (?:only )?(?:public\.)?([a-z_]+)`)

var splitTables = []string{"document_block_texts", "document_block_text_store", "block_refs", "graph_nodes", "graph_tuples"}

func classOf(sql string) statementClass {
	sql = strings.ToLower(sql)
	if sql == "commit" {
		return commitTake
	}
	if strings.Contains(sql, "with e(kind, id, block_id, text)") {
		return excerptTake
	}
	for _, written := range writtenTable.FindAllStringSubmatch(sql, -1) {
		switch table := written[2]; {
		case written[1] != "":
		case table == "document_blocks" && strings.Contains(sql, "update document_blocks d set node_kind"):
			return movedWrite
		case table == "document_blocks" || slices.Contains(splitTables, table):
			return splitWrite
		default:
			return lastWrite
		}
	}
	if strings.Contains(sql, "from events") {
		return eventRead
	}
	return planRead
}

type probed struct {
	hold, inDatabase time.Duration
	reads            time.Duration
	split            time.Duration
	last             time.Duration
	writes           int
}

func (p probed) lastBatch(extra int) time.Duration { return p.reads + p.last + p.of(extra) }

func (p probed) of(writes int) time.Duration {
	return p.split * time.Duration(writes) / time.Duration(max(p.writes, 1))
}

const extraWrites = 500

func (h *lockHolds) probe(t *testing.T, service *Service, log *statementLog, made lockMeasurement, document string) probed {
	t.Helper()
	version := h.newest(t, document)
	h.keepIndex(t, document, "before")
	log.clear()
	measured := h.measure(t, made, lockHoldStop, nil, h.pass(service, document, version))
	hold := measured.longest()
	statements := log.under(hold)
	if len(statements) == 0 {
		t.Fatalf("%s: the server reported no statement under the lock", measured.name())
	}
	if strings.EqualFold(statements[len(statements)-1].sql, "rollback") {
		t.Errorf("%s: the longest hold, %s, stored nothing. The server gives no time for a statement that it cancels, so the time outside the database below holds that statement", measured.name(), rounded(hold.Held()))
	}
	sums, bySQL, order := map[statementClass]time.Duration{}, map[string]time.Duration{}, []string{}
	result := probed{hold: hold.Held()}
	for _, statement := range statements {
		if _, seen := bySQL[statement.sql]; !seen {
			order = append(order, statement.sql)
		}
		bySQL[statement.sql] += statement.took
		sums[classOf(statement.sql)] += statement.took
		result.inDatabase += statement.took
	}
	for _, sql := range order {
		say("STATEMENT %s: %s, %s: %.160s", measured.name(), rounded(bySQL[sql]), classOf(sql), sql)
	}
	for _, class := range slices.Sorted(maps.Keys(sums)) {
		say("CLASS %s: %s: %s", measured.name(), class, rounded(sums[class]))
	}
	h.keepIndex(t, document, "after")
	result.writes = h.changedRows(t)
	result.reads, result.split = sums[planRead], sums[splitWrite]
	result.last = sums[movedWrite] + sums[lastWrite] + sums[excerptTake] + sums[commitTake]
	parsing := h.parsedAgain(t, document)
	outside := result.hold - result.inDatabase
	say("PROBE %s: the hold %s: in the database %s, outside it %s, of which one parse of the version, timed apart, %s; %d rows of blocks and links came or went",
		measured.name(), rounded(result.hold), rounded(result.inDatabase), rounded(outside), rounded(parsing), result.writes)
	left := max(0, lockHoldLimit-result.reads)
	say("PROBE %s: with the plan's reads (%s), %d writes fit in %s, and %d writes take %s; what only the last batch writes takes %s, with the reads and %d more writes %s",
		measured.name(), rounded(result.reads), int64(left)*int64(result.writes)/max(1, int64(result.split)), lockHoldLimit,
		extraWrites, rounded(result.reads+result.of(extraWrites)), rounded(result.last), extraWrites, rounded(result.lastBatch(extraWrites)))
	say("PROBE %s: the plan's own work outside the database is at most %s, which each batch repeats beside its reads", measured.name(), rounded(max(0, outside-parsing)))
	h.forget(t, document)
	return result
}

func (h *lockHolds) changedRows(t *testing.T) int {
	t.Helper()
	const blocks, links = `select block_id from kept_%s_document_blocks`, `select block_id, kind, to_kind, to_id from kept_%s_block_refs`
	var changed int
	for _, rows := range []string{blocks, links} {
		before, after := fmt.Sprintf(rows, "before"), fmt.Sprintf(rows, "after")
		var count int
		if err := h.database.Pool.QueryRow(context.Background(), `select
			(select count(*) from (`+before+` except `+after+`) gone) + (select count(*) from (`+after+` except `+before+`) came)`).Scan(&count); err != nil {
			t.Fatalf("count the rows the pass changed: %v", err)
		}
		changed += count
	}
	return changed
}

func (h *lockHolds) parsedAgain(t *testing.T, document string) time.Duration {
	t.Helper()
	stored, err := versions.Text(context.Background(), h.database.Pool, document, h.newest(t, document))
	if err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	runtime.GC()
	started := time.Now()
	if _, err := pmdoc.ParseRendering(stored.Text); err != nil {
		t.Fatalf("parse the newest version: %v", err)
	}
	return time.Since(started)
}

func (h *lockHolds) probeLastBatch(t *testing.T, run int) {
	service, log := h.statementService(t)
	h.probe(t, service, log, lockMeasurement{row: "A", run: run, what: "every block moved, " + planTasksCounted() + " replaced"},
		h.moved(t, service, fmt.Sprintf("probe-moved-%d", run)))
}

func (h *lockHolds) probeOwnTargets(t *testing.T, run int) {
	service, log := h.statementService(t)
	for index, variant := range []struct{ what, change string }{
		{"every block replaced, each citing its own issue", ""},
		{"the same with no row in refs, so that every link waits", `delete from refs where from_kind = 'artifact' and from_id = $1::uuid::text`},
		{"the same with an index that the release before wrote", `update document_block_versions set store_version = null where artifact_id = $1::uuid`},
	} {
		document := h.citingReplaced(t, service, fmt.Sprintf("probe-citing-%d-%d", index, run))
		if variant.change != "" {
			h.replica(t, variant.change, document)
		}
		h.probe(t, service, log, lockMeasurement{row: "B", run: run, what: variant.what}, document)
	}
}

const mostTaskLinks = 45_000

func linkOf(index int) string { return fmt.Sprintf("dispatch://CORE-%d", firstCitedIssue+index) }

func linkingTasks(links int) string {
	return planTasks("n", func(task int) string {
		cited := []string{fmt.Sprintf("Task %d reads", task)}
		for index := task; index < links; index += lockHoldPlanTasks {
			cited = append(cited, linkOf(index))
		}
		return strings.Join(cited, " ")
	})
}

const linksEachParagraph = 5

func linkingParagraphs(links int) string {
	return paragraphs((links+linksEachParagraph-1)/linksEachParagraph, func(paragraph int) string {
		cited := []string{}
		for index := paragraph * linksEachParagraph; index < min(links, (paragraph+1)*linksEachParagraph); index++ {
			cited = append(cited, linkOf(index))
		}
		return strings.Join(cited, " ")
	})
}

func (h *lockHolds) probePlanTasksFullOfLinks(t *testing.T, run int) {
	service, log := h.statementService(t)
	links := min(most(mostTaskLinks, linkingTasks), most(mostTaskLinks, linkingParagraphs))
	document := h.indexed(t, service, fmt.Sprintf("probe-links-%d", run), linkingParagraphs(links))
	h.settledAsPage(t, service, document, replacedBy(parsedBlocks(t, linkingTasks(links))))
	say("PROBE C run %d: %d links on %d plan tasks, before on %d paragraphs", run, links, lockHoldPlanTasks, (links+linksEachParagraph-1)/linksEachParagraph)
	h.probe(t, service, log, lockMeasurement{row: "C", run: run, what: planTasksCounted() + " full of links replace the paragraphs that held them"}, document)
}

const (
	specBytes        = 780_000
	specHistoryBytes = 8_000_000
	specParagraph    = 300
)

func specMarkdown() string {
	return paragraphs(specBytes/(specParagraph+2), func(index int) string { return specLine(index, 0) })
}

func specLine(index, edit int) string {
	line := fmt.Sprintf("Spec-%05d at edit %d.", index, edit)
	for word := index + edit; len(line) < specParagraph; word++ {
		line += fmt.Sprintf(" word%d", word*7919%100003)
	}
	return line[:specParagraph]
}

// Each edit is large, so that the history is whole before compaction may fold its oldest rows (compactTail).
func (h *lockHolds) spec(t *testing.T, slug string) string {
	t.Helper()
	document := h.written(t, h.service, slug, specMarkdown())
	const each, enough = 1000, 100
	for edit := 1; edit <= enough; edit++ {
		h.changedAsPage(t, h.service, document, func(tree *pmdoc.Node) *pmdoc.Node {
			for offset := range each {
				index := (edit*each + offset) % len(tree.Children)
				tree.Children[index].Children = []*pmdoc.Node{{Type: "text", Text: specLine(index, edit)}}
			}
			return tree
		})
		if _, size := h.storedEdits(t, document); size >= specHistoryBytes {
			before := h.newest(t, document)
			settleNow(h.service, document)
			h.requireSettled(t, h.service, document, before)
			return document
		}
	}
	t.Fatalf("%d edits of the spec left less than %d bytes of history", enough, specHistoryBytes)
	return ""
}

func (h *lockHolds) storedEdits(t *testing.T, document string) (rows, size int64) {
	t.Helper()
	if err := h.database.Pool.QueryRow(context.Background(),
		`select count(*), coalesce(sum(octet_length(update)), 0)::bigint from doc_updates where artifact_id = $1::uuid`, document).Scan(&rows, &size); err != nil {
		t.Fatalf("read the size of the stored edits: %v", err)
	}
	return rows, size
}

func (h *lockHolds) probeReads(t *testing.T, run int) {
	for _, read := range []struct {
		what    string
		written func(slug string) string
	}{
		{"the first document of row 1", func(slug string) string { return h.written(t, h.service, slug, breaks("read")) }},
		{"the third document of row 1", func(slug string) string { return h.written(t, h.service, slug, citingParagraphs("Read")) }},
		{"a spec of 0.78 MB with 8 MB of history", func(slug string) string { return h.spec(t, slug) }},
	} {
		slug := fmt.Sprintf("probe-read-%d-%s", run, strings.Fields(read.what)[1])
		document := read.written(slug)
		h.timeReads(t, fmt.Sprintf("R run %d, %s", run, read.what), document)
		h.forget(t, document)
	}
}

func (h *lockHolds) timeReads(t *testing.T, name, document string) {
	t.Helper()
	ctx := context.Background()
	timed := func(what string, read func() error) time.Duration {
		t.Helper()
		runtime.GC()
		started := time.Now()
		if err := read(); err != nil {
			t.Fatalf("%s, %s: %v", name, what, err)
		}
		took := time.Since(started)
		say("PROBE %s: %s: %s", name, what, rounded(took))
		return took
	}
	// The open page's rendering is kept until the page changes, so the change makes the read render again.
	h.changedAsPage(t, h.service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsedBlocks(t, "Added.\n")...)
		return tree
	})
	open := timed("the read of the open page", func() error {
		_, _, err := h.service.TextWithBlocks(ctx, document)
		return err
	})
	rows, size := h.storedEdits(t, document)
	say("PROBE %s: %d stored edits of %d bytes", name, rows, size)
	versioned := NewPgVersioned(h.database)
	var loaded LoadedDocument
	folded := timed("the fold of the stored edits, with its read and decode", func() (err error) {
		loaded, err = versioned.LoadDocument(ctx, document)
		return err
	})
	var tree *pmdoc.Node
	folded += timed("the tree of the folded document", func() (err error) {
		tree, err = readFragment(loaded.Doc)
		return err
	})
	folded += timed("the blocks of the folded document with their offsets", func() error {
		_, _, err := pmdoc.RenderWithBlockOffsets(tree)
		return err
	})
	var stored versions.Stored
	version := h.newest(t, document)
	both := timed("the read of one stored version", func() (err error) {
		stored, err = versions.Text(ctx, h.database.Pool, document, version)
		return err
	})
	both += timed("the parse of one stored version", func() error {
		_, err := stored.Tree()
		return err
	})
	both += timed("the parse that versionTree makes", func() error {
		_, err := pmdoc.ParseRendering(stored.Text)
		return err
	})
	say("PROBE %s: the open page %s, the fold %s; R is the longer, %s", name, rounded(open+both), rounded(folded+both), rounded(max(open, folded)+both))
}

func readFragment(doc *crdt.Doc) (*pmdoc.Node, error) {
	if doc == nil {
		return nil, errors.New("the document has no stored edit")
	}
	return pmdoc.Read(doc.GetXmlFragment(fragmentName))
}
