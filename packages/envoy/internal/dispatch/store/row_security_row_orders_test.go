package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// statementOrders is the order in which the server's statements lock several rows of a table that can take its keys from
// another one. Nothing compares it with the statements, so whoever writes one that locks several rows in another order has
// to enter that here. A further order of a table leaves out leading columns that the statement gives one value.
var statementOrders = map[string][]string{
	"ask_followers":      {"ask_id, session_id"},
	"asks":               {"id", "created_at, id"},
	"block_refs":         {"artifact_id, block_id, to_kind, to_id, kind"},
	"ci_check_runs":      {"check_run_id"},
	"ci_check_suites":    {"check_suite_id"},
	"ci_commit_statuses": {"lower(repo), head_sha, context"},
	"ci_workflow_jobs":   {"job_id"},
	"ci_workflow_runs":   {"run_id, run_attempt"},
	// No statement takes comments by id, as a propagation does. The refresh of a document's anchors takes them by created_at,
	// id, and a key fill that meets it gives up its wait before PostgreSQL looks for a deadlock.
	"comments":                    {"id", "created_at, id"},
	"delivery_pull_requests":      {`repo collate "c", number`},
	"document_block_versions":     {"artifact_id"},
	"document_blocks":             {"artifact_id, block_id"},
	"embeddings":                  {"kind, id"},
	"events":                      {"id"},
	"going_runs":                  {"id"},
	"graph_nodes":                 {"kind, id", "id"},
	"merge_bot_stagings":          {"repo, id"},
	"merge_window_merge_groups":   {"received_at, repo, head_sha"},
	"messages":                    {"created_at, id"},
	"pull_request_heads":          {`repo collate "c", number`, `repo collate "c"`},
	"pull_request_link_reads":     {"number"},
	"pull_request_window_facts":   {"number"},
	"refs":                        {"to_kind, to_id"},
	"user_agent_reply_read":       {"reply_id"},
	"user_agent_thread_dismissed": {"message_id"},
	"user_threads":                {"thread_id"},
}

// TestARestampTakesRowsInTheOrderOfTheServersStatements: a table whose rows a statement of the server locks in an order,
// and that takes its keys from another table, is restamped in the same order, or the registry says why the two need
// no order.
func TestARestampTakesRowsInTheOrderOfTheServersStatements(t *testing.T) {
	t.Parallel()
	passes := func(parent, child string) bool {
		return RowSecurityClasses[parent].installed() && RowSecurityClasses[child].installed() && len(RowSecurityClasses.passesTo(parent, child)) != 0
	}
	names := slices.Sorted(maps.Keys(RowSecurityClasses))
	for table, orders := range statementOrders {
		class := RowSecurityClasses[table]
		if !class.installed() || !slices.ContainsFunc(names, func(parent string) bool { return passes(parent, table) }) {
			continue
		}
		ordered := class.OrdersRestamp || slices.ContainsFunc(names, func(child string) bool { return passes(table, child) })
		switch held := strings.Join(class.KeyOrder, ", "); {
		case ordered && !slices.Contains(orders, held):
			t.Errorf("a propagation locks rows of %s by %q, and the server's statements by %q: want one order", table, held, orders)
		case !ordered && class.MeetsInOneRow == "":
			t.Errorf("the server's statements lock rows of %s by %q, and a propagation writes them in no order: want OrdersRestamp, or MeetsInOneRow with the reason", table, orders)
		}
	}
	for _, name := range names {
		if class := RowSecurityClasses[name]; (class.OrdersRestamp || class.MeetsInOneRow != "") && statementOrders[name] == nil {
			t.Errorf("%s says how a propagation meets a statement that locks several of its rows, and statementOrders knows no such statement", name)
		}
	}
}

type restampedRows struct {
	table  string
	row    string
	insert string
	move   string
}

// TestAKeyMoveTakesRowsInTheirKeyOrder: for each table with OrdersRestamp, an item with two rows there changes its project
// while another transaction locks the two in their key order. Both finish. Without OrdersRestamp they deadlock.
func TestAKeyMoveTakesRowsInTheirKeyOrder(t *testing.T) {
	t.Parallel()
	const (
		moveDocument = `update artifacts set project_key = 'BETA' where id = $1`
		moveQuestion = `update asks set issue_key = 'BETA-1' where id = $1`
	)
	restamped := []restampedRows{
		{"ask_followers", "session_id", `insert into ask_followers (ask_id, session_id) values (split_part($1, '#', 1)::uuid, $1)`, moveQuestion},
		{"document_blocks", "block_id", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values (split_part($1, '#', 1)::uuid, $1, $1, 'paragraph', 'sum', 'a block', 1, now(), right($1, 1)::int)`, moveDocument},
		{"embeddings", "id", `insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', $1, 'a window', 'hash')`, moveDocument},
	}
	for name, class := range RowSecurityClasses {
		if class.OrdersRestamp && !slices.ContainsFunc(restamped, func(rows restampedRows) bool { return rows.table == name }) {
			t.Errorf("%s has OrdersRestamp, and this test moves no item with rows there", name)
		}
	}
	for _, rows := range restamped {
		for _, ordered := range []bool{true, false} {
			t.Run(rows.table+map[bool]string{true: " with OrdersRestamp", false: " without it"}[ordered], func(t *testing.T) {
				t.Parallel()
				proveRestampOrder(t, rows, ordered)
			})
		}
	}
}

func proveRestampOrder(t *testing.T, rows restampedRows, ordered bool) {
	t.Helper()
	const (
		moving  = "97000000-0000-4000-8000-000000000001"
		staying = "97000000-0000-4000-8000-000000000002"
		carol   = `{"kind":"user","id":"carol"}`
	)
	ctx := testwait.Context(t)
	database, classes := openTestStore(t), contentSQLRegistry()
	if !ordered {
		class := classes[rows.table]
		class.OrdersRestamp = false
		classes[rows.table] = class
	}
	installPropagation(t, database, classes)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'ALPHA', 'moving', 'Moving', 'doc', $3), ($2, 'ALPHA', 'staying', 'Staying', 'doc', $3)`, moving, staying, carol)
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'ALPHA-1', $3, 'The one that moves?'), ($2, 'ALPHA-1', $3, 'The one that stays?')`, moving, staying, carol)
	for _, row := range []string{moving + "#2", staying + "#1", moving + "#1"} {
		changeRow(t, database, rows.insert, row)
	}

	hold := `select from ` + rows.table + ` where ` + rows.row + ` = $1 for no key update`
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, hold, moving+"#1"); err != nil {
		t.Fatal(err)
	}
	mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	// These plans read the rows as they are stored, so nothing but the lock's own order puts the first one first.
	for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
		"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
		if _, err := mover.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	moved := startRowSecurityStatement(t, ctx, mover, rows.move, moving)
	if err, early := awaitBlockedBy(t, database, holderPID, moverPID, moved); early {
		t.Fatalf("the key move did not wait for the held row: %v", err)
	}
	_, holderErr := holder.Exec(ctx, hold, moving+"#2")
	if holderErr == nil {
		holderErr = holder.Commit(ctx)
	} else if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	moveErr := testwait.Receive(t, "the key move after the holder ends", moved)
	if moveErr == nil {
		moveErr = mover.Commit(ctx)
	}
	if !ordered {
		if !ReadSQLState(holderErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(moveErr).Is(pgerrcode.DeadlockDetected) {
			t.Fatalf("the two did not deadlock: the holder %v, the key move %v", holderErr, moveErr)
		}
		return
	}
	if holderErr != nil || moveErr != nil {
		t.Fatalf("the two cannot both finish: the holder %v, the key move %v", holderErr, moveErr)
	}
	for row, want := range map[string]string{moving + "#1": "BETA", moving + "#2": "BETA", staying + "#1": "ALPHA"} {
		var project *string
		if err := database.Pool.QueryRow(ctx, `select project_key from `+rows.table+` where `+rows.row+` = $1`, row).Scan(&project); err != nil {
			t.Fatal(err)
		}
		if deref(project) != want {
			t.Errorf("the row %s of %s is in project %q, want %s", row, rows.table, deref(project), want)
		}
	}
}
