package speedcorpus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CountedTables are the tables whose counts the speed tests read by index-only scans.
var CountedTables = []string{
	"access_group_members", "artifacts", "asks", "components", "delivery_rank_issue_revisions", "events",
	"issue_component_members", "issue_components", "issue_links", "issue_resolved", "issues",
	"merge_window_repositories", "people", "priority_members", "priority_nodes", "priority_tuples",
	"project_access", "projects", "pull_request_heads", "workflow_merge_inclusions",
	"workflow_run_launches", "workflow_run_reports", "workflow_task_carried_heads",
	"workflow_task_pull_requests", "workflow_task_slots",
}

// HoldStill turns autovacuum off for each counted table and its TOAST table, so no vacuum or
// analyze the server starts on its own changes what a test reads.
func HoldStill(ctx context.Context, database *store.Store) error {
	for _, table := range CountedTables {
		if _, err := database.Pool.Exec(ctx,
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)"); err != nil {
			return fmt.Errorf("turn autovacuum off for %s: %w", table, err)
		}
	}
	return nil
}

// RecomputePriorityProjections writes priority_members and issue_resolved for every issue, as the
// projections' triggers would have written them.
func RecomputePriorityProjections(ctx context.Context, database *store.Store) error {
	if _, err := database.Pool.Exec(ctx, `
		select priority_members_recompute(array(select key from issues), null, false),
		       issue_resolved_recompute(array(select key from issues), false)`); err != nil {
		return fmt.Errorf("recompute priority_members and issue_resolved over the corpus: %w", err)
	}
	return nil
}

// settleWhat is what Settle waits for, in its error where the wait ends first.
const settleWhat = "an index-only scan of each table the counts read to read no row from the heap, and none of their rows dead"

// Settle holds the counted tables still (HoldStill), vacuums and analyzes the whole database, then
// vacuums again each counted table an index-only count still reads from its heap, or that holds a
// dead row, until none does. It waits as testwait waits in a helper (testwait.InHelper): until the
// test binary's deadline less testwait's margin. It also stops when ctx ends, which bounds it in a
// program that is no test (storetest.BuildSnapshotFilled's snapshotFillBound on a Fill); ctx also
// cancels each statement it sends. It answers how many vacuums it ran; where the wait or ctx ends
// first, its error holds the last reading.
func Settle(ctx context.Context, database *store.Store) (int, error) {
	if err := HoldStill(ctx, database); err != nil {
		return 0, err
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (analyze, index_cleanup on, disable_page_skipping on)"); err != nil {
		return 0, fmt.Errorf("vacuum and analyze the corpus: %w", err)
	}
	vacuums, reading := 1, ""
	var failed error
	// ended is failed once ctx has ended: the corpus did not settle within ctx's bound.
	ended := func() error {
		return fmt.Errorf("speedcorpus.Settle: ctx ended (%w) before %s; after %d vacuums the last reading was: %s",
			context.Cause(ctx), settleWhat, vacuums, reading)
	}
	waited := testwait.InHelper("speedcorpus.Settle", settleWhat, func() bool {
		if ctx.Err() != nil {
			failed = ended()
			return true
		}
		unsettled, read, err := Unsettled(ctx, database)
		if err != nil {
			failed = err
			if ctx.Err() != nil {
				failed = ended()
			}
			return true
		}
		reading = read
		unsettled = append(unsettled, "issues") // PLANT: never settles
		if len(unsettled) == 0 {
			return true
		}
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (index_cleanup on, disable_page_skipping on) "+strings.Join(unsettled, ", ")); err != nil {
			failed = fmt.Errorf("vacuum %s again: %w", strings.Join(unsettled, ", "), err)
			if ctx.Err() != nil {
				failed = ended()
			}
			return true
		}
		vacuums++
		return false
	})
	if failed != nil {
		return vacuums, failed
	}
	if waited != nil {
		return vacuums, fmt.Errorf("%w; after %d vacuums the last reading was: %s", waited, vacuums, reading)
	}
	return vacuums, nil
}

// CountedRelations reads each counted table ($1) and its TOAST table: its table, its name, whether
// it is TOAST, whether autovacuum is off, its pages, its all-visible pages and its dead rows.
const CountedRelations = `
	select counted.tablename, c.oid::regclass::text, c.relkind = 't',
		coalesce(c.reloptions @> array['autovacuum_enabled=false'], false),
		c.relpages, c.relallvisible, coalesce(s.n_dead_tup, 0)
	from unnest($1::text[]) counted(tablename)
	join pg_class h on h.oid = counted.tablename::regclass
	join pg_class c on c.oid in (h.oid, h.reltoastrelid)
	left join pg_stat_all_tables s on s.relid = c.oid
	order by counted.tablename, c.oid`

// Unsettled answers the counted tables that are not settled, and what was read of them: a TOAST
// table with a page that is not all-visible or a dead row, or a table whose index-only count reads
// a row from its heap or that holds a dead row. A counted table whose autovacuum is on fails it.
func Unsettled(ctx context.Context, database *store.Store) ([]string, string, error) {
	type relationState struct {
		Table, Name    string
		Toast, Off     bool
		Pages, Visible int
		Dead           int64
	}
	rows, err := database.Pool.Query(ctx, CountedRelations, CountedTables)
	if err != nil {
		return nil, "", fmt.Errorf("read the state of the tables the counts read: %w", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relationState])
	if err != nil {
		return nil, "", fmt.Errorf("read the state of the tables the counts read: %w", err)
	}
	unsettled, readings := []string{}, []string{}
	for _, relation := range states {
		if !relation.Off {
			return nil, "", fmt.Errorf("autovacuum is on for %s, which HoldStill turns off", relation.Name)
		}
		var reading string
		if relation.Toast {
			if relation.Visible != relation.Pages || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %d of %d pages all-visible, %d rows dead", relation.Name, relation.Visible, relation.Pages, relation.Dead)
			}
		} else {
			scan, fetches, err := HeapFetches(ctx, database, relation.Name)
			if err != nil {
				return nil, "", err
			}
			if scan != "Index Only Scan" {
				return nil, "", fmt.Errorf("a count of every row of %s reads it by a %s, so no index-only scan says whether its pages are all-visible", relation.Name, scan)
			}
			if fetches != 0 || relation.Dead != 0 {
				reading = fmt.Sprintf("%s: %.0f heap fetches, %d rows dead", relation.Name, fetches, relation.Dead)
			}
		}
		if reading == "" {
			continue
		}
		readings = append(readings, reading)
		if !slices.Contains(unsettled, relation.Table) {
			unsettled = append(unsettled, relation.Table)
		}
	}
	return unsettled, strings.Join(readings, "; "), nil
}

type plannedNode struct {
	NodeType    string        `json:"Node Type"`
	HeapFetches float64       `json:"Heap Fetches"`
	Plans       []plannedNode `json:"Plans"`
}

// HeapFetches counts every row of relation with sequential and bitmap scans off, and answers the
// scan that read it and the rows it fetched from the heap.
func HeapFetches(ctx context.Context, database *store.Store, relation string) (string, float64, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("begin the count of %s: %w", relation, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off", "set local max_parallel_workers_per_gather = 0"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return "", 0, fmt.Errorf("%s to count %s: %w", setting, relation, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) select count(*) from "+relation).Scan(&raw); err != nil {
		return "", 0, fmt.Errorf("count the rows of %s: %w", relation, err)
	}
	var plans []struct {
		Plan plannedNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return "", 0, fmt.Errorf("read the plan of the count of %s: %d plans, %v", relation, len(plans), err)
	}
	scan := plans[0].Plan
	for len(scan.Plans) > 0 {
		scan = scan.Plans[0]
	}
	return scan.NodeType, scan.HeapFetches, nil
}
