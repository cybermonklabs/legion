//go:build testhooks

package store

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation applies each migration after the baseline and reads the locks that it
// holds: at the end of its transaction, or while it waits for a holder where it builds or drops an index concurrently,
// which no transaction may. None takes ACCESS EXCLUSIVE on a relation of the held list, the tables that long reads hold,
// but those that readLockFormMigrations names. Each of these also runs behind a holder of each relation whose
// saves or reads it holds up, and has to show one of the lock forms (lockTrace).
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	lockForms := readLockFormMigrations(t)
	allMigrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}

	var pending []pgmigrate.Migration
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		if m.Baseline == nil {
			pending = append(pending, m)
			pendingSet[strings.TrimSuffix(m.Name, ".up.sql")] = true
		}
	}

	// wantAboveAccessRead is the exact locks above ACCESS SHARE that a migration takes on relations of
	// the baseline, keyed by migration stem, with each relation's lock modes in ascending alphabetical
	// order.
	wantAboveAccessRead := map[string]map[string][]string{
		"20261230110130_merge_bot_staging_departure_issues": {
			"merge_bot_stagings": {"AccessExclusiveLock"},
		},
		"20261230231800_merge_window_repairs_read_owed": {
			"merge_window_repairs": {"AccessExclusiveLock"},
		},
		"20261231234500_event_actor_reader": {},
		"20261231202300_graph_edges_block_membership": {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261231213000_person_nodes": {},
		"20261231213001_graph_tuples_person_nodes": {
			"graph_tuples": {"ShareRowExclusiveLock"},
		},
		"20261231213002_comments_person_nodes": {
			"comments": {"ShareRowExclusiveLock"},
		},
		"20261231213003_artifacts_person_nodes": {
			"artifacts": {"ShareRowExclusiveLock"},
		},
		"20270101054100_graph_supertags_work_records": {
			"graph_nodes": {"RowExclusiveLock"}, "graph_tuples": {"RowExclusiveLock"},
		},
		"20270101054200_graph_nodes_plan_attributes": {
			"graph_nodes": {"ShareUpdateExclusiveLock"},
		},
		"20270101054300_graph_tuples_priority_in": {
			"graph_tuples": {"ShareUpdateExclusiveLock"},
		},
		"20270101054400_graph_tuples_advances": {
			"graph_tuples": {"ShareUpdateExclusiveLock"},
		},
		"20270101054500_graph_tuples_moved_links": {
			"graph_tuples": {"ShareUpdateExclusiveLock"},
		},
		"20270101054600_graph_work_record_trigger_functions": {},
		"20270101054700_graph_tuples_work_record_triggers": {
			"graph_tuples": {"ShareRowExclusiveLock"},
		},
		"20270101054800_graph_nodes_work_record_triggers": {
			"graph_nodes": {"ShareRowExclusiveLock"},
		},
		"20270101054900_graph_tuples_numbers":       {},
		"20270101055000_graph_store_copy_functions": {},
		"20270101055100_graph_store_copy": {
			"priority_nodes":  {"ShareRowExclusiveLock"},
			"priority_tuples": {"ShareRowExclusiveLock"},
			"workflow_nodes":  {"ShareRowExclusiveLock"},
			"workflow_tuples": {"ShareRowExclusiveLock"},
		},
		"20270101082500_drop_search_queue_notifications": {
			"search_items_queue": {"AccessExclusiveLock"},
		},
		"20270101082501_drop_event_notifications": {
			"events": {"AccessExclusiveLock"},
		},
		"20270101151037_events_issue_stopped": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20270101153000_graph_tuples_left_out_rows": {
			"graph_tuples": {"AccessExclusiveLock"},
		},
		"20270101230811_older_search_work_refused": {},
		"20270101230812_events_delivery_columns_gone": {
			"events": {"AccessExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20270101230813_drop_event_delivery_rollout": {},
		"20270102050000_pull_request_heads_window_facts": {
			"pull_request_heads": {"AccessExclusiveLock"},
		},
		"20270102050001_pull_request_facts_functions": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050002_pull_request_facts_copy_1": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050003_pull_request_facts_copy_2": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050004_pull_request_facts_copy_3": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050005_pull_request_facts_copy_4": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050006_pull_request_facts_copy_5": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050007_pull_request_facts_copy_6": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050008_pull_request_facts_copy_7": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050009_pull_request_facts_copy_8": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050010_pull_request_facts_copy_9": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050011_pull_request_facts_copy_10": {
			"pull_request_heads": {"RowExclusiveLock", "RowShareLock"},
		},
		"20270102050012_pull_request_facts_shared": {
			"merge_bot_pull_request_claims": {"ExclusiveLock", "RowExclusiveLock", "ShareRowExclusiveLock"},
			"pull_request_heads":            {"ExclusiveLock", "RowExclusiveLock", "RowShareLock", "ShareRowExclusiveLock", "ShareUpdateExclusiveLock"},
			"pull_request_window_facts":     {"ExclusiveLock", "RowExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20270102050013_pull_request_head_in_repo_reads_the_row": {},
		"20270102050014_pull_request_heads_named_issue": {
			"pull_request_heads": {"ShareUpdateExclusiveLock"},
		},
		userAgentsMigration: {
			"key_fills":        {"RowExclusiveLock"},
			"user_agent_pin":   {"RowExclusiveLock", "ShareRowExclusiveLock"},
			"user_agent_read":  {"RowExclusiveLock", "ShareRowExclusiveLock"},
			"user_agent_state": {"RowExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20270102070000_pull_request_facts_filled_once_more": {
			"pull_request_heads": {"RowExclusiveLock"},
		},
		"20270102070001_pull_request_functions_read_the_row": {},
		"20270102070002_drop_merge_bot_pull_request_claims": {
			"pull_request_heads": {"AccessExclusiveLock"},
		},
		"20270102070003_drop_check_scope_owe_window_repository": {
			"merge_window_repositories": {"AccessExclusiveLock"},
		},
		"20270102070004_drop_window_repository_and_sight": {
			"pull_request_window_facts": {"AccessExclusiveLock"},
		},
		"20270102051855_graph_tuples_moved_links_in": {
			"graph_tuples": {"ShareUpdateExclusiveLock"},
		},
		"20270102055302_graph_supertag_claim_plan": {
			"graph_nodes": {"RowExclusiveLock"}, "graph_tuples": {"RowExclusiveLock"},
		},
		"20270102085125_comments_check_in_report": {
			"comments": {"AccessExclusiveLock"},
		},
		"20270102085126_comments_check_in_report_check_in": {
			"comments": {"ShareRowExclusiveLock"},
		},
		"20270102085127_comments_check_in_report_due": {
			"comments": {"ShareUpdateExclusiveLock"},
		},
	}

	wantAboveAccessRead["20270102075001_pull_request_claims_from_the_item"] = map[string][]string{}
	wantAboveAccessRead["20270102075002_pull_request_heads_claims_gone"] = map[string][]string{
		"pull_request_heads": {"AccessExclusiveLock"},
	}
	wantAboveAccessRead["20261230200008_comments_broadcast_id_fkey"] = map[string][]string{
		"broadcasts": {"ShareRowExclusiveLock"},
		"comments":   {"ShareRowExclusiveLock"},
	}
	wantAboveAccessRead["20261230200016_comments_moved"] = map[string][]string{
		"comments": {"AccessExclusiveLock"},
	}
	wantAboveAccessRead["20261230200017_comments_answer_target"] = map[string][]string{
		"comments": {"AccessExclusiveLock"},
	}
	wantAboveAccessRead["20270101182000_comment_note"] = map[string][]string{
		"comments": {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
	}
	wantAboveAccessRead["20261230200104_message_bridge"] = map[string][]string{
		"ask_rewrites":                {"ShareRowExclusiveLock"},
		"comment_deliveries":          {"ShareRowExclusiveLock"},
		"comments":                    {"ShareRowExclusiveLock"},
		"going_request_posts":         {"ShareRowExclusiveLock"},
		"item_person_mentions":        {"ShareRowExclusiveLock"},
		"message_deliveries":          {"ShareRowExclusiveLock"},
		"message_send_request_keys":   {"ShareRowExclusiveLock"},
		"messages":                    {"ShareRowExclusiveLock"},
		"post_body_history":           {"ShareRowExclusiveLock"},
		"user_agent_thread_dismissed": {"ShareRowExclusiveLock"},
	}

	wantStems := make([]string, 0, len(wantAboveAccessRead))
	for stem := range wantAboveAccessRead {
		wantStems = append(wantStems, stem)
	}
	slices.Sort(wantStems)
	for _, stem := range wantStems {
		if !pendingSet[stem] {
			t.Fatalf("wantAboveAccessRead names %s, which is no migration after the baseline",
				stem)
		}
	}

	db := openEmptyTestStore(t)
	if _, err := db.applyPending(ctx, allMigrations, pgmigratetest.Through(allMigrations, 0)); err != nil {
		t.Fatalf("migrate through the baseline that covers no other file of the set: %v", err)
	}

	existingRelations := map[string]bool{}
	relRows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p', 'v')
	`)
	if err != nil {
		t.Fatalf("list the baseline's relations: %v", err)
	}
	for relRows.Next() {
		var name string
		if err := relRows.Scan(&name); err != nil {
			relRows.Close()
			t.Fatalf("scan existing relation name: %v", err)
		}
		existingRelations[name] = true
	}
	if err := relRows.Err(); err != nil {
		t.Fatalf("read existing relations: %v", err)
	}

	heldRelations := map[string]bool{
		"graph_nodes":             true,
		"artifacts":               true,
		"comments":                true,
		"messages":                true,
		"message_blocks":          true,
		"asks":                    true,
		"document_blocks":         true,
		"issues":                  true,
		"artifact_versions":       true,
		"graph_tuples":            true,
		"document_block_texts":    true,
		"ask_block_texts":         true,
		"comment_block_texts":     true,
		"projects":                true,
		"document_search":         true,
		"embeddings":              true,
		"refs":                    true,
		"block_refs":              true,
		"ask_block_refs":          true,
		"comment_block_refs":      true,
		"message_block_refs":      true,
		"comment_blocks":          true,
		"ask_blocks":              true,
		"events":                  true,
		"issue_components":        true,
		"issue_links":             true,
		"components":              true,
		"issue_component_members": true,
	}
	for rel := range heldRelations {
		if !existingRelations[rel] {
			t.Fatalf("held relation %s is not in the baseline", rel)
		}
	}

	control, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = control.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := control.Exec(ctx, "alter table public.comments add column lock_control text; select from public.asks limit 0", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	runnerConn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect migration runner connection: %v", err)
	}
	defer runnerConn.Close(ctx)

	var runnerPID int32
	if err := runnerConn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&runnerPID); err != nil {
		t.Fatalf("read runner backend pid: %v", err)
	}

	// readRelationLocks reads every relation lock that pid holds or waits for: a lock a
	// non-transactional migration requests while the holder below blocks it is not granted yet,
	// and it is the lock the migration takes once the holder ends.
	readRelationLocks := func(pid int32) (map[string][]string, error) {
		rows, err := db.Pool.Query(ctx, `
			select distinct c.relname, l.mode
			from pg_locks l
			join pg_class c on c.oid = l.relation
			where l.pid = $1
			  and l.locktype = 'relation'
			  and l.database = (select oid from pg_database where datname = current_database())
			  and c.relnamespace = current_schema()::regnamespace
			  and c.relkind in ('r', 'p', 'v')
			order by c.relname, l.mode
		`, pid)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		locks := map[string][]string{}
		for rows.Next() {
			var rel, mode string
			if err := rows.Scan(&rel, &mode); err != nil {
				return nil, err
			}
			locks[rel] = append(locks[rel], mode)
		}
		return locks, rows.Err()
	}
	controlLocks, err := readRelationLocks(int32(BackendPID(control)))
	if err != nil {
		t.Fatal(err)
	}
	if got := heldRelationLockErrors(controlLocks, existingRelations, nil, heldRelations); !slices.Equal(got, []string{"comments"}) {
		t.Fatalf("a transaction that alters comments and reads asks violates the rule on %v, want [comments]; its locks: %v", got, controlLocks)
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// waiting reports whether pid waits for a lock of any kind: a relation lock that a holder's
	// ROW EXCLUSIVE conflicts with, or the virtualxid wait of a concurrent index build.
	waiting := func(pid int32) (bool, error) {
		var blocked bool
		err := db.Pool.QueryRow(ctx,
			`select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&blocked)
		return blocked, err
	}

	probe := lockProbe{ctx: ctx, db: db, runner: runnerConn, locks: readRelationLocks}
	var standing map[string]standingRelation
	checkLocks := func(m pgmigrate.Migration, locks, wantAbove map[string][]string, hasWant bool) {
		t.Helper()
		name := m.Name
		existing := map[string]bool{}
		for relation := range standing {
			existing[relation] = true
		}
		_, gone := droppedRelations(t, ctx, runnerConn, standing)
		for _, relation := range heldRelationLockErrors(locks, existing, gone, heldRelations) {
			t.Errorf("%s took AccessExclusiveLock on held relation %s beside another existing relation", name, relation)
		}
		aboveRead := map[string][]string{}
		rels := make([]string, 0, len(locks))
		for rel := range locks {
			if existingRelations[rel] {
				rels = append(rels, rel)
			}
		}
		slices.Sort(rels)
		for _, rel := range rels {
			for _, mode := range locks[rel] {
				if mode == "AccessShareLock" {
					continue
				}
				t.Logf("%s lock on existing relation %s: %s", name, rel, mode)
				if heldRelations[rel] && mode == "AccessExclusiveLock" && !slices.Contains(lockForms, name) {
					t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list",
						name, rel)
				}
				aboveRead[rel] = append(aboveRead[rel], mode)
			}
		}
		if len(aboveRead) == 0 {
			t.Logf("%s took no lock above AccessShareLock on any existing relation", name)
		}
		if !hasWant {
			return
		}
		checkedRels := make([]string, 0, len(aboveRead)+len(wantAbove))
		for rel := range aboveRead {
			checkedRels = append(checkedRels, rel)
		}
		for rel := range wantAbove {
			if _, ok := aboveRead[rel]; !ok {
				checkedRels = append(checkedRels, rel)
			}
		}
		slices.Sort(checkedRels)
		for _, rel := range checkedRels {
			got, want := aboveRead[rel], wantAbove[rel]
			if !slices.Equal(got, want) {
				t.Errorf("%s locked existing relation %s with %v, want %v", name, rel, got, want)
			}
		}
	}

	for _, m := range pending {
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		wantAbove, hasWant := wantAboveAccessRead[stem]
		standing = readStandingRelations(t, ctx, db)

		if !m.NonTransactional {
			if slices.Contains(lockForms, m.Name) {
				failures := probe.failures(t, m.SQL, standing)
				for _, failure := range failures[:min(len(failures), 3)] {
					t.Errorf("%s %s", m.Name, failure)
				}
				if more := len(failures) - 3; more > 0 {
					t.Errorf("%s breaks the lock forms %d more times", m.Name, more)
				}
			}
			tx, err := runnerConn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", m.Name, err)
			}
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("apply %s: %v", m.Name, err)
			}
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read pg_locks during %s: %v", m.Name, err)
			}
			checkLocks(m, locks, wantAbove, hasWant)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", m.Name, err)
			}
			if err := pgmigrate.Record(ctx, runnerConn, versionTable, m); err != nil {
				t.Fatalf("record applied %s: %v", m.Name, err)
			}
			continue
		}

		t.Logf("%s builds or drops an index concurrently, and holds up no save and no read", m.Name)
		// A non-transactional migration builds or drops an index concurrently. A third connection
		// holds ROW EXCLUSIVE on the migration's table, which a drop names only through its index,
		// so the statement waits on that transaction after it takes its own lock. The test reads
		// pg_locks from db.Pool while the statement waits, then releases the holder and waits for
		// the migration to finish.
		tables := pgmigrate.TouchedTables(m.SQL)
		if dropped := droppedConcurrentIndex.FindStringSubmatch(m.SQL); dropped != nil {
			var table string
			if err := db.Pool.QueryRow(ctx, "select indrelid::regclass::text from pg_index where indexrelid = to_regclass($1)", dropped[1]).Scan(&table); err != nil {
				t.Fatalf("read the table of the index %s drops: %v", m.Name, err)
			}
			tables = append(tables, table)
		}
		if len(tables) == 0 {
			t.Fatalf("non-transactional migration %s names no table to lock", m.Name)
		}
		holderConn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect lock holder for %s: %v", m.Name, err)
		}
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			holderConn.Close(ctx)
			t.Fatalf("begin holder tx for %s: %v", m.Name, err)
		}
		// release ends the holder's transaction and closes its connection, once. It runs after the
		// locks are read and on every exit, so a wait that gave up leaves the migration free to end.
		var rollbackErr error
		release := sync.OnceFunc(func() {
			rollbackErr = holderTx.Rollback(ctx)
			holderConn.Close(ctx)
		})
		defer release()
		for _, table := range tables {
			stmt := fmt.Sprintf("lock table %s in row exclusive mode",
				pgx.Identifier{table}.Sanitize())
			if _, err := holderTx.Exec(ctx, stmt); err != nil {
				t.Fatalf("lock %s in row exclusive mode for %s: %v", table, m.Name, err)
			}
		}

		// done closes after Exec returns and publishes execErr. Register the join only once the
		// migration starts, after runnerConn's Close defer, so every exit releases and joins first.
		var execErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, execErr = runnerConn.Exec(ctx, m.SQL)
		}()
		defer func() {
			release()
			<-done
		}()

		observed := testwait.Until(t, fmt.Sprintf("%s to wait on the holder and hold a relation lock", m.Name), func() (map[string][]string, bool) {
			blocked, err := waiting(runnerPID)
			var locks map[string][]string
			if err == nil && blocked {
				locks, err = readRelationLocks(runnerPID)
			}
			if err != nil {
				t.Fatalf("poll pg_locks during %s: %v", m.Name, err)
			}
			if blocked && len(locks) > 0 {
				return locks, true
			}
			select {
			case <-done:
				t.Fatalf("%s finished before its locks were observed (err=%v)", m.Name, execErr)
			default:
			}
			return locks, false
		})

		release()
		<-done
		if rollbackErr != nil {
			t.Fatalf("rollback holder tx for %s: %v", m.Name, rollbackErr)
		}
		if execErr != nil {
			t.Fatalf("apply %s: %v", m.Name, execErr)
		}
		checkLocks(m, observed, wantAbove, hasWant)
		if err := pgmigrate.Record(ctx, runnerConn, versionTable, m); err != nil {
			t.Fatalf("record applied %s: %v", m.Name, err)
		}
	}
}

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)

func readLockFormMigrations(t *testing.T) []string {
	t.Helper()
	names, faults, err := lockFormMigrations(os.DirFS("testdata"), shippedMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
	return names
}
