package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation reads the older release's
// up-migration files and SHA-256 digests from testdata/older_migrations.txt, selects every
// embedded migration whose file name is absent from that file or whose digest differs from it,
// and applies each selected migration in version order over a fresh store that ran every other
// embedded migration, as a deployed database of the older release meets them as pending. It
// reads from pg_locks every lock each migration's connection holds on a table or view that
// existed before this change's migrations ran, it logs every lock above ACCESS SHARE, and it logs
// how long each transactional migration holds its locks. No migration of this change takes
// ACCESS EXCLUSIVE on a relation of the held list, the 28 tables that long reads hold and that
// the pre-deploy census refuses that lock on, but an admitted pair. Each table of this branch's
// row security has a migration of its own, so each of them takes one lock of SHARE or stronger
// and holds no table while it waits for another (plan v140, rd-merge condition 10). Each
// admission is one exact pair, a migration and the one held table it locks (admittedHeldLocks),
// with the reason a sample of the production database's locks measured for that table
// (heldTableWaits), and the pair must be in the migration's exact list; a later migration that
// locks an admitted table is still refused. Each of main's eleven migrations, each of the
// branch's row-security migrations of one table and each other migration of an admitted pair
// has an exact list of locks above ACCESS SHARE; a later migration added to migrations/ enters
// the selected set without an edit to this test and is held to the held-list check. The two
// restatements take ACCESS EXCLUSIVE on graph_edges, which the held list leaves out, because a
// sample of the production database's locks found graph_edges with no holder in 66.5% of
// samples, with gaps up to 9.2 s.
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	// Not parallel: it gives each concurrent index build a 10 s wall-clock window to be seen waiting on its holder's lock, which the load of the package's tests beside it could stretch.
	ctx := context.Background()

	older := readOlderMigrations(t, "testdata/older_migrations.txt")

	allMigrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	embeddedByName := make(map[string]pgmigrate.Migration, len(allMigrations))
	for _, m := range allMigrations {
		embeddedByName[m.Name] = m
	}

	olderNames := make([]string, 0, len(older))
	for name := range older {
		olderNames = append(olderNames, name)
	}
	slices.Sort(olderNames)
	for _, name := range olderNames {
		if _, ok := embeddedByName[name]; !ok {
			t.Fatalf("testdata/older_migrations.txt names %s, which migrations/ does not hold", name)
		}
	}

	// allMigrations is in version order, so pending keeps that order.
	var pending []pgmigrate.Migration
	var pendingStems []string
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		oldSum, ok := older[m.Name]
		if ok && oldSum == m.Checksum {
			continue
		}
		stem := strings.TrimSuffix(m.Name, ".up.sql")
		pending = append(pending, m)
		pendingStems = append(pendingStems, stem)
		pendingSet[stem] = true
	}
	if len(pending) == 0 {
		t.Fatal("no embedded migration differs from testdata/older_migrations.txt")
	}

	// wantAboveAccessRead is the exact locks above ACCESS SHARE, on relations that existed before
	// this change, of main's eleven migrations, of this branch's row-security migrations of one
	// table each and of the five migrations of one table that lock issues or projects, keyed by
	// migration stem, with each relation's lock modes in ascending alphabetical order.
	wantAboveAccessRead := map[string]map[string][]string{
		"20261116081010_block_pointer_targets_present": {},
		"20261116172615_graph_nodes_proposed_index": {
			"graph_nodes": {"ShareUpdateExclusiveLock"},
		},
		"20261117042519_block_moved_to_lens": {},
		"20261122230406_interaction_source": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261122230407_graph_nodes_interaction_live_index": {
			"graph_nodes": {"ShareUpdateExclusiveLock"},
		},
		"20261123174710_lens_catalogue": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		"20261123174720_lens_catalogue_further_kinds": {
			"graph_nodes":  {"RowExclusiveLock"},
			"graph_tuples": {"RowExclusiveLock"},
		},
		storeClassRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		lastRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261128165629_row_security_projects":                      {"projects": {"AccessExclusiveLock"}},
		"20261128165630_row_security_issues":                        {"issues": {"AccessExclusiveLock"}},
		"20261128165631_row_security_repo_projects":                 {"repo_projects": {"AccessExclusiveLock"}},
		"20261128165632_row_security_architecture_sources":          {"architecture_sources": {"AccessExclusiveLock"}},
		"20261128165633_row_security_architecture_snapshots":        {"architecture_snapshots": {"AccessExclusiveLock"}},
		"20261128165634_row_security_components":                    {"components": {"AccessExclusiveLock"}},
		"20261128165635_row_security_component_depends":             {"component_depends": {"AccessExclusiveLock"}},
		"20261128165636_row_security_issue_component_members":       {"issue_component_members": {"AccessExclusiveLock"}},
		"20261128165637_row_security_component_facts":               {"component_facts": {"AccessExclusiveLock"}},
		"20261128165638_row_security_related_checks":                {"related_checks": {"AccessExclusiveLock"}},
		"20261128165639_row_security_search_term_stats":             {"search_term_stats": {"AccessExclusiveLock"}},
		"20261128165640_row_security_search_term_totals":            {"search_term_totals": {"AccessExclusiveLock"}},
		"20261128165641_row_security_near_copy_checks":              {"near_copy_checks": {"AccessExclusiveLock"}},
		"20261128165642_row_security_spec_check_results":            {"spec_check_results": {"AccessExclusiveLock"}},
		"20261128165643_row_security_project_access":                {"project_access": {"AccessExclusiveLock"}},
		"20261128165644_row_security_project_role_holder_marks":     {"project_role_holder_marks": {"AccessExclusiveLock"}},
		"20261128165645_row_security_legion_settings":               {"legion_settings": {"AccessExclusiveLock"}},
		"20261128165646_row_security_legion_reads":                  {"legion_reads": {"AccessExclusiveLock"}},
		"20261128165647_row_security_legion_observations":           {"legion_observations": {"AccessExclusiveLock"}},
		"20261128165648_row_security_legion_current":                {"legion_current": {"AccessExclusiveLock"}},
		"20261128165649_row_security_legion_event_cursors":          {"legion_event_cursors": {"AccessExclusiveLock"}},
		"20261128165650_row_security_legion_event_parts":            {"legion_event_parts": {"AccessExclusiveLock"}},
		"20261128165651_row_security_going_requests":                {"going_requests": {"AccessExclusiveLock"}},
		"20261128165652_row_security_search_text_versions":          {"search_text_versions": {"AccessExclusiveLock"}},
		"20261128165653_row_security_user_threads":                  {"user_threads": {"AccessExclusiveLock"}},
		"20261128165654_row_security_issue_external_links":          {"issue_external_links": {"AccessExclusiveLock"}},
		"20261128165655_row_security_issue_components":              {"issue_components": {"AccessExclusiveLock"}},
		"20261128165656_row_security_handoffs":                      {"handoffs": {"AccessExclusiveLock"}},
		"20261128165657_row_security_design_gates":                  {"design_gates": {"AccessExclusiveLock"}},
		"20261128165658_row_security_issue_role_holders":            {"issue_role_holders": {"AccessExclusiveLock"}},
		"20261128165659_row_security_check_results":                 {"check_results": {"AccessExclusiveLock"}},
		"20261128165700_row_security_write_suggestions":             {"write_suggestions": {"AccessExclusiveLock"}},
		"20261128165701_row_security_embedding_issue_sources":       {"embedding_issue_sources": {"AccessExclusiveLock"}},
		"20261128165702_row_security_user_issue_state":              {"user_issue_state": {"AccessExclusiveLock"}},
		"20261128165703_row_security_pull_request_heads":            {"pull_request_heads": {"AccessExclusiveLock"}},
		"20261128165704_row_security_issue_links":                   {"issue_links": {"AccessExclusiveLock"}},
		"20261128165705_row_security_asks":                          {"asks": {"AccessExclusiveLock"}},
		"20261128165706_row_security_comments":                      {"comments": {"AccessExclusiveLock"}},
		"20261128165707_row_security_comment_watermarks":            {"comment_watermarks": {"AccessExclusiveLock"}},
		"20261128165708_row_security_search_term_queue":             {"search_term_queue": {"AccessExclusiveLock"}},
		"20261128165709_row_security_artifacts":                     {"artifacts": {"AccessExclusiveLock"}},
		"20261128165710_row_security_artifact_versions":             {"artifact_versions": {"AccessExclusiveLock"}},
		"20261128165711_row_security_doc_updates":                   {"doc_updates": {"AccessExclusiveLock"}},
		"20261128165712_row_security_doc_snapshots":                 {"doc_snapshots": {"AccessExclusiveLock"}},
		"20261128165713_row_security_doc_checkpoints":               {"doc_checkpoints": {"AccessExclusiveLock"}},
		"20261128165714_row_security_artifact_reviews":              {"artifact_reviews": {"AccessExclusiveLock"}},
		"20261128165715_row_security_doc_pending_authors":           {"doc_pending_authors": {"AccessExclusiveLock"}},
		"20261128165716_row_security_document_blocks":               {"document_blocks": {"AccessExclusiveLock"}},
		"20261128165717_row_security_block_refs":                    {"block_refs": {"AccessExclusiveLock"}},
		"20261128165718_row_security_document_block_versions":       {"document_block_versions": {"AccessExclusiveLock"}},
		"20261128165719_row_security_document_block_texts":          {"document_block_texts": {"AccessExclusiveLock"}},
		"20261128165720_row_security_document_indexed_versions":     {"document_indexed_versions": {"AccessExclusiveLock"}},
		"20261128165721_row_security_document_edit_notices":         {"document_edit_notices": {"AccessExclusiveLock"}},
		"20261128165722_row_security_decision_keeps":                {"decision_keeps": {"AccessExclusiveLock"}},
		"20261128165723_row_security_doc_ask_block_authors":         {"doc_ask_block_authors": {"AccessExclusiveLock"}},
		"20261128165724_row_security_doc_conditional_edit_queue":    {"doc_conditional_edit_queue": {"AccessExclusiveLock"}},
		"20261128165725_row_security_document_search":               {"document_search": {"AccessExclusiveLock"}},
		"20261128165726_row_security_doc_closed_edit_sources":       {"doc_closed_edit_sources": {"AccessExclusiveLock"}},
		"20261128165727_row_security_user_document_reads":           {"user_document_reads": {"AccessExclusiveLock"}},
		"20261128165728_row_security_comment_mentions":              {"comment_mentions": {"AccessExclusiveLock"}},
		"20261128165729_row_security_comment_deliveries":            {"comment_deliveries": {"AccessExclusiveLock"}},
		"20261128165730_row_security_comment_blocks":                {"comment_blocks": {"AccessExclusiveLock"}},
		"20261128165731_row_security_comment_block_texts":           {"comment_block_texts": {"AccessExclusiveLock"}},
		"20261128165732_row_security_comment_block_state":           {"comment_block_state": {"AccessExclusiveLock"}},
		"20261128165733_row_security_comment_block_refs":            {"comment_block_refs": {"AccessExclusiveLock"}},
		"20261128165734_row_security_comment_fallback_copies":       {"comment_fallback_copies": {"AccessExclusiveLock"}},
		"20261128165735_row_security_ask_followers":                 {"ask_followers": {"AccessExclusiveLock"}},
		"20261128165736_row_security_ask_blocks":                    {"ask_blocks": {"AccessExclusiveLock"}},
		"20261128165737_row_security_ask_block_texts":               {"ask_block_texts": {"AccessExclusiveLock"}},
		"20261128165738_row_security_ask_block_state":               {"ask_block_state": {"AccessExclusiveLock"}},
		"20261128165739_row_security_ask_block_refs":                {"ask_block_refs": {"AccessExclusiveLock"}},
		"20261128165740_row_security_user_ask_snooze":               {"user_ask_snooze": {"AccessExclusiveLock"}},
		"20261128165741_row_security_post_body_history":             {"post_body_history": {"AccessExclusiveLock"}},
		"20261128165742_row_security_messages":                      {"messages": {"AccessExclusiveLock"}},
		"20261128165743_row_security_message_deliveries":            {"message_deliveries": {"AccessExclusiveLock"}},
		"20261128165744_row_security_message_blocks":                {"message_blocks": {"AccessExclusiveLock"}},
		"20261128165745_row_security_message_block_state":           {"message_block_state": {"AccessExclusiveLock"}},
		"20261128165746_row_security_message_block_refs":            {"message_block_refs": {"AccessExclusiveLock"}},
		"20261128165747_row_security_user_agent_thread_dismissed":   {"user_agent_thread_dismissed": {"AccessExclusiveLock"}},
		"20261128165748_row_security_broadcasts":                    {"broadcasts": {"AccessExclusiveLock"}},
		"20261128165749_row_security_events":                        {"events": {"AccessExclusiveLock"}},
		"20261128165750_row_security_project_access_changes":        {"project_access_changes": {"AccessExclusiveLock"}},
		"20261128165751_row_security_outbox_role_copy_expiries":     {"outbox_role_copy_expiries": {"AccessExclusiveLock"}},
		"20261128165752_row_security_outbox_role_undelivered_notes": {"outbox_role_undelivered_notes": {"AccessExclusiveLock"}},
		"20261128165753_row_security_graph_nodes":                   {"graph_nodes": {"AccessExclusiveLock"}},
		"20261128165754_row_security_graph_tuples":                  {"graph_tuples": {"AccessExclusiveLock"}},
		"20261128165755_row_security_refs":                          {"refs": {"AccessExclusiveLock"}},
		"20261128165756_row_security_workflow_nodes":                {"workflow_nodes": {"AccessExclusiveLock"}},
		"20261128165757_row_security_workflow_tuples":               {"workflow_tuples": {"AccessExclusiveLock"}},
		"20261128165758_row_security_priority_nodes":                {"priority_nodes": {"AccessExclusiveLock"}},
		"20261128165759_row_security_priority_tuples":               {"priority_tuples": {"AccessExclusiveLock"}},
		"20261128165800_row_security_embeddings":                    {"embeddings": {"AccessExclusiveLock"}},
		"20261128165801_row_security_embedding_window_states":       {"embedding_window_states": {"AccessExclusiveLock"}},
		"20261128165802_row_security_going_events":                  {"going_events": {"AccessExclusiveLock"}},
		"20261128165803_row_security_going_request_posts":           {"going_request_posts": {"AccessExclusiveLock"}},
		"20261128165804_row_security_check_result_retractions":      {"check_result_retractions": {"AccessExclusiveLock"}},
		"20261130181114_issues_repo_lower":                          {"issues": {"AccessExclusiveLock"}},
		"20261202191818_projects_closing_since":                     {"projects": {"AccessExclusiveLock"}},
		"20261202191819_projects_closing_seen_at":                   {"projects": {"AccessExclusiveLock"}},
		"20261202191856_projects_private_since": {
			"projects": {"AccessExclusiveLock", "RowExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20261202234015_limited_member_own_writes": {"projects": {"AccessExclusiveLock"}},
		"20261206140000_refs_store_forms_owed":     {},
		"20261206140100_refs_forms_store_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
	}

	wantStems := make([]string, 0, len(wantAboveAccessRead))
	for stem := range wantAboveAccessRead {
		wantStems = append(wantStems, stem)
	}
	slices.Sort(wantStems)
	for _, stem := range wantStems {
		if !pendingSet[stem] {
			t.Fatalf("wantAboveAccessRead names %s, which is not among this change's migrations",
				stem)
		}
	}

	// The database runs every embedded migration except this change's own, as a deployed
	// database of the older release has run them.
	db := openEmptyTestStore(t)
	if err := db.migrate(ctx, migrationsWithout(t, pendingStems...)); err != nil {
		t.Fatalf("migrate without this change's migrations: %v", err)
	}

	existingRelations := map[string]bool{}
	relRows, err := db.Pool.Query(ctx, `
		select relname from pg_class
		where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p', 'v')
	`)
	if err != nil {
		t.Fatalf("list existing relations before this change's migrations: %v", err)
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

	// heldRelations is the held list: the 28 tables that long reads hold, on which the
	// pre-deploy census refuses an ACCESS EXCLUSIVE lock.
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
			t.Fatalf("held relation %s does not exist before this change's migrations", rel)
		}
	}

	// admittedHeldLocks is each migration whose ACCESS EXCLUSIVE on a relation of the held list is
	// admitted, keyed by stem, with the one held table it locks: this branch's row-security
	// migration of each held table, and each migration of one table that locks issues or projects.
	// heldTableWaits gives each table's reason. An admission is that one pair: the migration's
	// lock on another held table, or another migration's lock on the admitted one, is refused.
	admittedHeldLocks := map[string]string{
		"20261128165629_row_security_projects":                "projects",
		"20261128165630_row_security_issues":                  "issues",
		"20261128165634_row_security_components":              "components",
		"20261128165636_row_security_issue_component_members": "issue_component_members",
		"20261128165655_row_security_issue_components":        "issue_components",
		"20261128165704_row_security_issue_links":             "issue_links",
		"20261128165705_row_security_asks":                    "asks",
		"20261128165706_row_security_comments":                "comments",
		"20261128165709_row_security_artifacts":               "artifacts",
		"20261128165710_row_security_artifact_versions":       "artifact_versions",
		"20261128165716_row_security_document_blocks":         "document_blocks",
		"20261128165717_row_security_block_refs":              "block_refs",
		"20261128165719_row_security_document_block_texts":    "document_block_texts",
		"20261128165725_row_security_document_search":         "document_search",
		"20261128165730_row_security_comment_blocks":          "comment_blocks",
		"20261128165731_row_security_comment_block_texts":     "comment_block_texts",
		"20261128165733_row_security_comment_block_refs":      "comment_block_refs",
		"20261128165736_row_security_ask_blocks":              "ask_blocks",
		"20261128165737_row_security_ask_block_texts":         "ask_block_texts",
		"20261128165739_row_security_ask_block_refs":          "ask_block_refs",
		"20261128165742_row_security_messages":                "messages",
		"20261128165744_row_security_message_blocks":          "message_blocks",
		"20261128165746_row_security_message_block_refs":      "message_block_refs",
		"20261128165749_row_security_events":                  "events",
		"20261128165753_row_security_graph_nodes":             "graph_nodes",
		"20261128165754_row_security_graph_tuples":            "graph_tuples",
		"20261128165755_row_security_refs":                    "refs",
		"20261128165800_row_security_embeddings":              "embeddings",
		"20261130181114_issues_repo_lower":                    "issues",
		"20261202191818_projects_closing_since":               "projects",
		"20261202191819_projects_closing_seen_at":             "projects",
		"20261202191856_projects_private_since":               "projects",
		"20261202234015_limited_member_own_writes":            "projects",
	}
	// No admission stands without its exact lock: each admitted migration is pending, lists
	// ACCESS EXCLUSIVE on its table in wantAboveAccessRead, and sets the lock_timeout its table's
	// reason states, and each reason is the reason of an admitted pair.
	admittedOn := map[string][]string{}
	admittedStems := make([]string, 0, len(admittedHeldLocks))
	for stem := range admittedHeldLocks {
		admittedStems = append(admittedStems, stem)
	}
	slices.Sort(admittedStems)
	for _, stem := range admittedStems {
		rel := admittedHeldLocks[stem]
		admittedOn[rel] = append(admittedOn[rel], stem)
		if !pendingSet[stem] {
			t.Errorf("admittedHeldLocks names %s, which is not among this change's migrations", stem)
			continue
		}
		if !heldRelations[rel] {
			t.Errorf("admittedHeldLocks admits %s's lock on %s, which is not a relation of the held list",
				stem, rel)
		}
		if !slices.Contains(wantAboveAccessRead[stem][rel], "AccessExclusiveLock") {
			t.Errorf("admittedHeldLocks admits %s's AccessExclusiveLock on %s, which wantAboveAccessRead does not list for it",
				stem, rel)
		}
		wait, ok := heldTableWaits[rel]
		if !ok {
			t.Errorf("admittedHeldLocks admits %s's lock on %s, for which heldTableWaits gives no reason",
				stem, rel)
			continue
		}
		setting := fmt.Sprintf("set local lock_timeout = '%s';", wait.lockTimeout)
		if !strings.Contains(embeddedByName[stem+".up.sql"].SQL, setting) {
			t.Errorf("%s does not hold the lock_timeout heldTableWaits gives %s: want %q in it",
				stem, rel, setting)
		}
	}
	for rel := range heldTableWaits {
		if len(admittedOn[rel]) == 0 {
			t.Errorf("heldTableWaits gives a reason for %s, on which admittedHeldLocks admits no lock", rel)
		}
	}
	if t.Failed() {
		t.FailNow()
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

	// waiting reports whether pid waits for a lock of any kind: a relation lock that a holder's
	// ROW EXCLUSIVE conflicts with, or the virtualxid wait of a concurrent index build.
	waiting := func(pid int32) (bool, error) {
		var blocked bool
		err := db.Pool.QueryRow(ctx,
			`select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&blocked)
		return blocked, err
	}

	checkLocks := func(name, stem string, locks, wantAbove map[string][]string, hasWant bool) {
		t.Helper()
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
				if heldRelations[rel] && mode == "AccessExclusiveLock" {
					if admittedHeldLocks[stem] == rel {
						t.Logf("%s's AccessExclusiveLock on %s, a relation of the held list, is admitted: %s",
							name, rel, heldTableWaits[rel].reason(rel, admittedOn[rel]))
					} else {
						t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list",
							name, rel)
					}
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

		if !m.NonTransactional {
			tx, err := runnerConn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", m.Name, err)
			}
			// The migration holds its locks from its first statement to its commit. The log gives
			// the deploy section the time each migration's catalog work holds them; a time
			// measured on a test database is no bound, so nothing asserts it. The pg_locks read
			// between the two spans is the test's own and is left out. A non-transactional
			// migration logs no time: the test keeps its build waiting on a holder, so its span
			// would measure the holder.
			start := time.Now()
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("apply %s: %v", m.Name, err)
			}
			statements := time.Since(start)
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read pg_locks during %s: %v", m.Name, err)
			}
			checkLocks(m.Name, stem, locks, wantAbove, hasWant)
			commitStart := time.Now()
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", m.Name, err)
			}
			commit := time.Since(commitStart)
			t.Logf("%s held its locks for %v (statements %v, commit %v)",
				m.Name, statements+commit, statements, commit)
			continue
		}

		// A non-transactional migration builds its index concurrently. A third connection holds
		// ROW EXCLUSIVE on every table pgmigrate.TouchedTables names for the migration, so the
		// build waits on that transaction after it takes its own lock. The test reads pg_locks
		// from db.Pool while the build waits, then releases the holder and waits for the
		// migration to finish.
		tables := pgmigrate.TouchedTables(m.SQL)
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
		for _, table := range tables {
			stmt := fmt.Sprintf("lock table %s in row exclusive mode",
				pgx.Identifier{table}.Sanitize())
			if _, err := holderTx.Exec(ctx, stmt); err != nil {
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				t.Fatalf("lock %s in row exclusive mode for %s: %v", table, m.Name, err)
			}
		}

		done := make(chan error, 1)
		go func() {
			_, execErr := runnerConn.Exec(ctx, m.SQL)
			done <- execErr
		}()

		var observed map[string][]string
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			blocked, err := waiting(runnerPID)
			if err == nil && blocked {
				observed, err = readRelationLocks(runnerPID)
			}
			if err != nil {
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				<-done
				t.Fatalf("poll pg_locks during %s: %v", m.Name, err)
			}
			if blocked {
				break
			}
			select {
			case execErr := <-done:
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				t.Fatalf("%s finished before its locks were observed (err=%v)", m.Name, execErr)
			case <-time.After(10 * time.Millisecond):
			}
		}

		if err := holderTx.Rollback(ctx); err != nil {
			holderConn.Close(ctx)
			<-done
			t.Fatalf("rollback holder tx for %s: %v", m.Name, err)
		}
		holderConn.Close(ctx)

		if execErr := <-done; execErr != nil {
			t.Fatalf("apply %s: %v", m.Name, execErr)
		}
		if len(observed) == 0 {
			t.Fatalf("timed out waiting for %s to wait on the holder and hold a relation lock", m.Name)
		}
		checkLocks(m.Name, stem, observed, wantAbove, hasWant)
	}
}

// drainSamples are the two windows of a sample of the production database's locks, in the order
// heldTableWait.samples holds them, each read at an interval of 0.5 s: the first read the 28 held
// tables, the second every table of this branch's row-security migrations of one table.
var drainSamples = [2]struct{ interval, start, end string }{
	{interval: "0.5 s", start: "2026-12-07T16:32:55Z", end: "2026-12-07T16:38:09Z"},
	{interval: "0.5 s", start: "2026-12-07T16:48:55Z", end: "2026-12-07T16:54:11Z"},
}

// heldTableWait is the reason a migration's ACCESS EXCLUSIVE on one held table is admitted: how
// long, in a sample of the production database's locks, such a lock would wait for the reads and
// writes before it on the table to end. lockTimeout is the lock_timeout each admitted migration
// on the table sets: 16 s, or longer where one attempt within 16 s is granted at under 90% of a
// window's times, so that it is granted at 90% or more of each window's; a lock wait that times
// out is tried again, as every lock wait is. samples holds the table's drainWait in each window
// of drainSamples.
type heldTableWait struct {
	lockTimeout string
	samples     [2]drainWait
}

// drainWait is one window's measure of a held table. share is the percentage of the window's
// times at which one attempt at ACCESS EXCLUSIVE asked for then is granted within lockTimeout;
// median, p90 and longest are the waits, in seconds, for the holders before it to end; and
// unresolved is the count of times at which a hold was still present at the window's end, so
// its wait is unknown, each of which share counts as a failure.
type drainWait struct {
	share, median, p90, longest float64
	unresolved                  int
}

// reason says, for the log, why migrations' ACCESS EXCLUSIVE on table is admitted.
func (w heldTableWait) reason(table string, migrations []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "each migration that locks %s (%s) sets lock_timeout %s", table,
		strings.Join(migrations, ", "), w.lockTimeout)
	for i, s := range w.samples {
		window := drainSamples[i]
		fmt.Fprintf(&b, "; a sample of the production database's locks, read every %s from %s to %s, "+
			"found one attempt granted within it at %.1f%% of its times, with a median wait of %.1f s, "+
			"a 90th percentile of %.1f s and a longest of %.1f s, and counted each of its %d unresolved times as a failure",
			window.interval, window.start, window.end, s.share, s.median, s.p90, s.longest, s.unresolved)
	}
	return b.String()
}

// heldTableWaits is the reason for each held table on which admittedHeldLocks admits a lock.
var heldTableWaits = map[string]heldTableWait{
	"artifact_versions": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.0, median: 9.2, p90: 14.7, longest: 16.8, unresolved: 10},
		{share: 90.0, median: 12.8, p90: 16.0, longest: 24.0, unresolved: 24},
	}},
	"artifacts": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.2, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"ask_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"ask_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"ask_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"asks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.2, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 97.1, median: 2.2, p90: 9.2, longest: 24.0, unresolved: 2},
	}},
	"comment_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"comment_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"comment_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"comments": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.2, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"components": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 1.7, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"document_block_texts": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.0, median: 9.2, p90: 14.7, longest: 16.8, unresolved: 10},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"document_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 93.4, median: 10.8, p90: 15.1, longest: 24.4, unresolved: 10},
		{share: 91.4, median: 12.8, p90: 15.4, longest: 24.0, unresolved: 24},
	}},
	"document_search": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 97.9, median: 9.0, p90: 14.6, longest: 16.8, unresolved: 5},
		{share: 91.8, median: 12.7, p90: 15.4, longest: 22.8, unresolved: 24},
	}},
	"embeddings": {lockTimeout: "58s", samples: [2]drainWait{
		{share: 90.4, median: 13.9, p90: 57.5, longest: 63.6, unresolved: 40},
		{share: 95.7, median: 12.7, p90: 15.9, longest: 23.3, unresolved: 24},
	}},
	"events": {lockTimeout: "20s", samples: [2]drainWait{
		{share: 90.0, median: 2.3, p90: 20.5, longest: 22.1, unresolved: 52},
		{share: 92.9, median: 2.2, p90: 12.8, longest: 40.0, unresolved: 5},
	}},
	"graph_nodes": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.1, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"graph_tuples": {lockTimeout: "23s", samples: [2]drainWait{
		{share: 90.2, median: 11.8, p90: 22.7, longest: 24.4, unresolved: 52},
		{share: 90.2, median: 13.1, p90: 23.0, longest: 40.0, unresolved: 24},
	}},
	"issue_component_members": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 1.7, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"issue_components": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 3.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.1, median: 2.2, p90: 4.8, longest: 14.1, unresolved: 5},
	}},
	"issue_links": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 3.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.1, median: 2.2, p90: 4.8, longest: 14.1, unresolved: 5},
	}},
	"issues": {lockTimeout: "17s", samples: [2]drainWait{
		{share: 94.1, median: 11.3, p90: 15.4, longest: 24.4, unresolved: 6},
		{share: 91.4, median: 12.9, p90: 16.4, longest: 24.6, unresolved: 24},
	}},
	"message_block_refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 99.6, median: 2.0, p90: 4.3, longest: 14.1, unresolved: 2},
	}},
	"message_blocks": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 92.9, median: 11.1, p90: 15.3, longest: 24.4, unresolved: 6},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"messages": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.3, median: 10.6, p90: 15.1, longest: 24.4, unresolved: 5},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"projects": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 96.4, median: 9.8, p90: 14.9, longest: 19.0, unresolved: 6},
		{share: 93.9, median: 12.5, p90: 15.3, longest: 17.9, unresolved: 24},
	}},
	"refs": {lockTimeout: "16s", samples: [2]drainWait{
		{share: 94.1, median: 2.8, p90: 13.7, longest: 24.4, unresolved: 6},
		{share: 97.1, median: 2.2, p90: 9.2, longest: 24.0, unresolved: 2},
	}},
}

// readOlderMigrations parses a file of `#` comments and `<file name> <sha256 hex>` lines into a
// map from file name to lowercase SHA-256 hex digest.
func readOlderMigrations(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	older := map[string]string{}
	for lineNo, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("%s:%d: expected `<file name> <sha256 hex>`, got %q", path, lineNo+1, line)
		}
		name, sum := fields[0], fields[1]
		if _, dup := older[name]; dup {
			t.Fatalf("%s:%d: duplicate entry for %s", path, lineNo+1, name)
		}
		older[name] = sum
	}
	return older
}
