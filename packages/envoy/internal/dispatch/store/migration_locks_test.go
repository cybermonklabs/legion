package store

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// firstLockFormVersion is the first migration that has to have one of the two lock forms (lockTrace).
const firstLockFormVersion = 20261225163002

const longestLockWait = 3 * time.Second

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation applies each new migration behind what the runner
// does before it, and reads its locks before it commits. From firstLockFormVersion on, each that holds up a save or a
// read also runs behind a holder of each of its relations, and has to show one of the two lock forms. A migration that
// builds or drops an index concurrently holds up neither, and is named in the log.
//
// The held list is this test's own rule: the 28 tables that long reads hold. No migration takes ACCESS EXCLUSIVE on one of
// them, but those that testdata/held_alone_migrations.txt names: each takes it on one held relation and locks no other
// existing relation in any mode.
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	older := readOlderMigrations(t, "testdata/older_migrations.txt")
	olderBodies := readOlderMigrations(t, "testdata/older_migration_bodies.txt")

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
		if _, ok := olderBodies[name]; !ok {
			t.Fatalf("testdata/older_migration_bodies.txt has no body digest of %s, which testdata/older_migrations.txt names", name)
		}
	}
	if extra := len(olderBodies) - len(older); extra != 0 {
		t.Fatalf("testdata/older_migration_bodies.txt names %d files that testdata/older_migrations.txt does not", extra)
	}

	// The comment of 20261125125702_after_merge_states.up.sql was corrected after the fixture's
	// commit: it printed the drops and the delete of its down file as separate statements to copy.
	// A database of the older release recorded the identity the fixture lists and applied that text,
	// and the runner accepts that row against the corrected file, through the file's replaces line
	// (pgmigrate.Reconcile), so it applies the file nowhere. The test prepares
	// the file with the rest rather than selecting it: selected, it would be missing from the
	// preparation when 20261203074731_deploy_fan_out, which the fixture lists unchanged, alters its
	// deploys. olderFixtureKeeps keeps it as it keeps every file whose replaces lines accept the
	// listed identity and whose body is the listed one; a text of the file whose body changed would
	// be selected, as every changed file is, so the test stops here instead.
	afterMergeStatesListed := pgmigrate.Identity{Name: "20261125125702_after_merge_states.up.sql", Checksum: "a8befc85b8bc53b6679e2d6f7829ca99018c6492df49baeaeaf04facbd61bd1c"}
	if older[afterMergeStatesListed.Name] != afterMergeStatesListed.Checksum {
		t.Fatalf("testdata/older_migrations.txt does not list %s", afterMergeStatesListed)
	}
	afterMergeStates := embeddedByName[afterMergeStatesListed.Name]
	olderRow := pgmigrate.Recorded{Version: afterMergeStates.Version, Identity: afterMergeStatesListed, Applied: afterMergeStatesListed.Checksum}
	if _, err := pgmigrate.Reconcile([]pgmigrate.Migration{afterMergeStates}, []pgmigrate.Recorded{olderRow}); err != nil {
		t.Fatalf("the runner refuses a database that applied %s against %s: %v", afterMergeStatesListed, afterMergeStates.Identity(), err)
	}
	if !olderFixtureKeeps(afterMergeStates, older, olderBodies) {
		t.Fatalf("%s changed its body since testdata/older_migration_bodies.txt, so the preparation would leave it out under 20261203074731_deploy_fan_out", afterMergeStates.Identity())
	}

	// allMigrations is in version order, so pending keeps that order. A baseline is never one of
	// this change's migrations: it runs only on a version table that records nothing, and the older
	// release's database records every file it covers.
	var pending []pgmigrate.Migration
	var pendingStems []string
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		if m.Baseline != nil || olderFixtureKeeps(m, older, olderBodies) {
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

	// wantAboveAccessRead is each of this change's migrations' exact locks above ACCESS
	// SHARE on relations that existed before this change, keyed by migration stem, with each
	// relation's lock modes in ascending alphabetical order. The two concurrent builds of the
	// write advice's indexes hold events to SHARE UPDATE EXCLUSIVE, which no read or write of an
	// event waits on, and the concurrent build of check_results_id_text holds check_results to the
	// same lock. The last three hold issues to SHARE UPDATE EXCLUSIVE, which no read or write
	// of an issue waits on: the fillfactor change, the concurrent build of
	// issues_in_flight_projects, and the concurrent drop of issues_in_flight.
	wantAboveAccessRead := map[string]map[string][]string{
		"20261223223505_document_block_position": {
			"document_blocks": {"AccessExclusiveLock"},
		},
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
		storeClassLastRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		probeRestatement: {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261206140000_refs_store_forms_owed": {},
		"20261206140100_refs_forms_store_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
		"20261210003351_events_issue_person_events": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261210003352_events_issue_session_writes": {
			"events": {"ShareUpdateExclusiveLock"},
		},
		"20261210232943_check_results_id_text": {
			"check_results": {"ShareUpdateExclusiveLock"},
		},
		"20261211023000_refs_result_forms_owed": {},
		"20261211023100_refs_forms_result_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
		"20261224033128_refs_one_source_owed": {},
		"20261224033129_refs_forms_one_source_relay_trigger": {
			"refs_forms_owed": {"ShareRowExclusiveLock"},
		},
		// The seed's cursor: one new table and its four rows. It reads no source table; the forms
		// duty seeds in batches of its own (refs.SeedOneSourceBatch).
		"20261224033130_refs_one_source_seed_cursor": {},
		// The ask block trigger: create trigger on document_blocks, three times.
		"20261224033131_document_blocks_asks_refs_forms_trigger": {
			"document_blocks": {"ShareRowExclusiveLock"},
		},
		"20261205093459_issues_fillfactor": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261207080200_issues_in_flight_projects": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261207080201_drop_issues_in_flight": {
			"issues": {"ShareUpdateExclusiveLock"},
		},
		"20261211035406_agent_token_scopes_issue_create": {
			"agent_tokens": {"AccessExclusiveLock"},
		},
		// The delivery-rank revisions live in tables of their own, so the only locks above ACCESS
		// SHARE are the trigger creations' SHARE ROW EXCLUSIVE, which no read waits on.
		// project_rank_orders is this change's own table, so its trigger locks no existing one.
		"20261212070412_delivery_rank_revisions":         {},
		"20261212070437_delivery_rank_project_revisions": {},
		"20261212070505_delivery_rank_issue_trigger": {
			"issues": {"ShareRowExclusiveLock"},
		},
		"20261212070521_delivery_rank_link_trigger": {
			"issue_links": {"ShareRowExclusiveLock"},
		},
		"20261212070554_delivery_rank_setting_trigger": {},
		"20261212092902_delivery_rank_visibility_trigger": {
			"projects": {"ShareRowExclusiveLock"},
		},
		// Adding the nullable token_write takes duty_holds' ACCESS EXCLUSIVE for the catalog write
		// alone. duty_holds is no held relation: the transactions that read it, the text-versions
		// fill's batch and the outbox's role-expiry check, are short, and each attempt's wait for the
		// lock is bounded by pgmigrate's LockTimeout (the migration's comment names what that wait
		// costs).
		"20261222023259_duty_holds_token_write": {
			"duty_holds": {"AccessExclusiveLock"},
		},
		// The nullable columns and the trigger of github_rate_limits take its ACCESS EXCLUSIVE and
		// SHARE ROW EXCLUSIVE. It is no held relation: each statement on it is one short row read or
		// upsert.
		"20261222194400_github_rate_limits_shared_until": {
			"github_rate_limits": {"AccessExclusiveLock", "ShareRowExclusiveLock"},
		},
		"20261222194902_agent_token_scopes_settings": {
			"agent_tokens": {"AccessExclusiveLock"},
		},
		"20261223003600_github_rate_limits_shared_started_at": {
			"github_rate_limits": {"AccessExclusiveLock"},
		},
		"20261224024523_file_text": {
			"artifacts": {"ShareRowExclusiveLock"},
		},
		"20261224024627_artifact_versions_file_text_trigger": {
			"artifact_versions": {"ShareRowExclusiveLock"},
		},
		"20261225163000_request_roles":    {},
		"20261225163001_viewer_functions": {},
		"20261225163002_graph_edges_security_invoker": {
			"graph_edges": {"AccessExclusiveLock"},
		},
		"20261225163003_delivery_views_security_invoker":                     {},
		"20261225163004_request_projection_owners":                           {},
		"20261225163005_role_for_build_function":                             {},
		"20261225163012_ci_repair_needs_security_invoker":                    {},
		"20261225163013_ci_lane_serving_security_invoker":                    {},
		"20261225163014_pull_request_serving_window_checks_security_invoker": {},
		"20261225163015_ci_receipt_uncovered_security_invoker":               {},
		"20261225194950_issue_row_security": {
			"issues": {"AccessExclusiveLock"},
		},
		"20261225194951_session_content_groups":     {},
		"20261225194952_issue_inheritance_function": {},
		"20261225194953_issue_search_function":      {},
		"20261225194954_issues_open_role": {
			"issues": {"AccessExclusiveLock"},
		},
		"20261227193000_priority_members_lock_shared_grant": {},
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
	heldAlone := readHeldAloneMigrations(t)
	for stem := range heldAlone {
		if !pendingSet[stem] {
			t.Fatalf("testdata/held_alone_migrations.txt names %s, which is not among this change's migrations", stem)
		}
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
	for _, control := range []struct {
		statement string
		alone     bool
		want      []string
	}{
		{"alter table public.comments add column lock_control text", false, []string{"comments"}},
		{"alter table public.comments add column lock_control text", true, nil},
		{"alter table public.comments add column lock_control text; select from public.messages limit 0", true, []string{"comments"}},
	} {
		tx, err := runnerConn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, control.statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		locks, err := readRelationLocks(runnerPID)
		if err != nil {
			t.Fatal(err)
		}
		if got := heldRelationLockErrors(locks, existingRelations, heldRelations, control.alone); !slices.Equal(got, control.want) {
			t.Fatalf("control: %q, named in the list = %t, is refused on %v, want %v; its locks: %v", control.statement, control.alone, got, control.want, locks)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// waiting reports whether pid waits for a lock of any kind: a relation lock that a holder's
	// ROW EXCLUSIVE conflicts with, or the virtualxid wait of a concurrent index build.
	waiting := func(pid int32) (bool, error) {
		var blocked bool
		err := db.Pool.QueryRow(ctx,
			`select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&blocked)
		return blocked, err
	}

	probe := newLockProbe(t, ctx, db, runnerConn, readRelationLocks)
	twoWaits := `set local lock_timeout = '3s';
		alter table public.comments add column lock_control text;
		alter table public.messages add column lock_control text;`
	if got := strings.Join(probe.failures(t, twoWaits, readStandingRelations(t, ctx, db)), "\n"); !strings.Contains(got, "waits for messages while it holds comments") {
		t.Fatalf("a file that waits 3 s for each of two tables shows %q, want the table that it waits for and the one that it holds", got)
	}

	var standing map[string]standingRelation
	checkLocks := func(m pgmigrate.Migration, locks, wantAbove map[string][]string, hasWant bool) {
		t.Helper()
		name := m.Name
		existing := map[string]bool{}
		for relation := range standing {
			existing[relation] = true
		}
		const positionColumnChecksum = "1cc5ca3b9cdfd7d59a57eee9ab50ecd1d69cf307fb531ea6bc84c845bb559fc2"
		shippedPosition := name == documentBlockPositionMigration && m.Checksum == positionColumnChecksum
		stem := strings.TrimSuffix(name, ".up.sql")
		_, alone := heldAlone[stem]
		refused := heldRelationLockErrors(locks, existing, heldRelations, alone)
		if alone && len(refused) == 0 {
			heldAlone[stem] = len(heldRelationLockErrors(locks, existing, heldRelations, false)) != 0
		}
		for _, relation := range refused {
			switch {
			case alone:
				t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list, beside another existing relation", name, relation)
			case !shippedPosition || relation != "document_blocks":
				t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list", name, relation)
			}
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
			sql := m.SQL
			if lock := lockBeforeMigration(m.Name); lock != "" {
				sql = lock + ";\n" + sql
			}
			if m.Version >= firstLockFormVersion {
				failures := probe.failures(t, sql, standing)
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
			if _, err := tx.Exec(ctx, sql); err != nil {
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
	}
	for stem, needed := range heldAlone {
		if !needed {
			t.Errorf("testdata/held_alone_migrations.txt names %s, which takes no ACCESS EXCLUSIVE lock on a held relation alone: take it off the list", stem)
		}
	}
}

// A standingRelation is a table or view that a migration finds. root is itself, or the partitioned table that it belongs to.
type standingRelation struct {
	root        string
	partitioned bool
}

func readStandingRelations(t *testing.T, ctx context.Context, db *Store) map[string]standingRelation {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `
		select c.relname, coalesce(root.relname, c.relname), c.relkind = 'p'
		from pg_class c left join pg_class root on root.oid = pg_partition_root(c.oid)
		where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p', 'v') and c.relname <> 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	standing := map[string]standingRelation{}
	var name string
	var relation standingRelation
	if _, err := pgx.ForEachRow(rows, []any{&name, &relation.root, &relation.partitioned}, func() error {
		standing[name] = relation
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return standing
}

// saveStoppingModes are the lock modes that hold up a save, each stronger than the one before. The last stops reads too.
var saveStoppingModes = []string{"ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}

func strongLocks(locks map[string][]string, standing map[string]standingRelation) map[string]string {
	strong := map[string]string{}
	for relation, modes := range locks {
		if _, stands := standing[relation]; !stands {
			continue
		}
		for _, mode := range saveStoppingModes {
			if slices.Contains(modes, mode) {
				strong[relation] = mode
			}
		}
	}
	return strong
}

// A lockTrace is what a migration that ran alone locked, of the relations that stand before it: those whose saves or reads
// it holds up, each with its strongest mode.
//
// While such a lock waits, every later request for the relation waits behind it. So a migration that locks one relation
// waits for it longestLockWait at most, and asks for its strongest lock there first. A migration that holds one relation
// and waits for the next can close a circle with a save, and Postgres may end the save. So a migration that locks several
// never waits: it is refused at once, which frees what it held, and the runner tries it again. Each try costs what the
// migration does before that, so it asks for its locks first. It stops the reads of no busy table (busy_tables.txt), which
// is seldom free. A partitioned table is several relations.
type lockTrace struct {
	// wait is the lock_timeout under which the first of these locks was asked for.
	wait time.Duration
	// worked is true where a command ran before the first of these locks was held.
	worked bool
	locks  map[string]string
}

func (l lockTrace) several(standing map[string]standingRelation) bool {
	several := len(l.locks) > 1
	for name := range l.locks {
		several = several || standing[name].partitioned
	}
	return several
}

// alone names what is wrong with the locks of a migration that ran alone.
func (l lockTrace) alone(standing map[string]standingRelation) []string {
	roots := map[string]bool{}
	for name := range l.locks {
		roots[standing[name].root] = true
	}
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(l.locks)) {
		if len(roots) > 1 && l.locks[name] == "AccessExclusiveLock" && busyTable(standing[name].root) {
			failures = append(failures, fmt.Sprintf("stops the reads of the busy table %s beside other relations", name))
		}
	}
	if l.worked && l.several(standing) {
		failures = append(failures, fmt.Sprintf("runs a command before it asks for the %d relations that it locks, and again on each try", len(l.locks)))
	}
	if len(l.locks) > 0 && !l.several(standing) && (l.wait <= 0 || l.wait > longestLockWait) {
		failures = append(failures, fmt.Sprintf("asks for %s under a lock_timeout of %s, want one above 0 and at most %s", strings.Join(slices.Collect(maps.Keys(l.locks)), ", "), l.wait, longestLockWait))
	}
	return failures
}

// A lockProbe runs a migration alone and behind holders of its relations, and takes each run back.
type lockProbe struct {
	ctx    context.Context
	db     *Store
	runner *pgx.Conn
	locks  func(pid int32) (map[string][]string, error)
}

// newLockProbe installs an event trigger that notes, before each command of a migration, the relation locks that stand
// and the lock_timeout.
func newLockProbe(t *testing.T, ctx context.Context, db *Store, runner *pgx.Conn, locks func(pid int32) (map[string][]string, error)) lockProbe {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, `
		create schema lock_probe;
		create table lock_probe.commands (at bigint generated always as identity, wait bigint not null, locks jsonb not null);
		create function lock_probe.note() returns event_trigger language plpgsql as $$
		begin
			if current_setting('lock_probe.notes', true) = 'on' then
				insert into lock_probe.commands (wait, locks)
				select extract(epoch from current_setting('lock_timeout')::interval) * 1000, coalesce(jsonb_object_agg(held.relname, held.modes), '{}')
				from (select c.relname, jsonb_agg(l.mode) as modes from pg_locks l join pg_class c on c.oid = l.relation
					where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')
					group by c.relname) held;
			end if;
		end $$;
		create event trigger lock_probe on ddl_command_start execute function lock_probe.note();`); err != nil {
		t.Fatalf("install the lock probe: %v", err)
	}
	return lockProbe{ctx: ctx, db: db, runner: runner, locks: locks}
}

// failures runs sql alone, then while another connection holds each relation that it locks as a save does, and as a read
// does where it stops the reads. It names what breaks the lock form.
func (p lockProbe) failures(t *testing.T, sql string, standing map[string]standingRelation) []string {
	t.Helper()
	trace := p.trace(t, sql, standing)
	failures := trace.alone(standing)
	for _, name := range slices.Sorted(maps.Keys(trace.locks)) {
		failures = append(failures, p.behind(t, sql, name, "row exclusive", trace, standing)...)
		if trace.locks[name] == "AccessExclusiveLock" {
			failures = append(failures, p.behind(t, sql, name, "access share", trace, standing)...)
		}
	}
	return failures
}

func (p lockProbe) begin(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := p.runner.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(p.ctx, fmt.Sprintf("set local lock_timeout = %d", pgmigrate.LockTimeout.Milliseconds())); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (p lockProbe) trace(t *testing.T, sql string, standing map[string]standingRelation) lockTrace {
	t.Helper()
	tx := p.begin(t)
	defer func() { _ = tx.Rollback(context.WithoutCancel(p.ctx)) }()
	if _, err := tx.Exec(p.ctx, "set local lock_probe.notes = 'on'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(p.ctx, sql); err != nil {
		t.Fatalf("run %.80s alone: %v", sql, err)
	}
	end, err := p.locks(int32(p.runner.PgConn().PID()))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(p.ctx, `select wait, locks from (select at, wait, locks from lock_probe.commands
		union all select null, (extract(epoch from current_setting('lock_timeout')::interval) * 1000)::bigint, null) command order by at nulls last`)
	if err != nil {
		t.Fatal(err)
	}
	trace := lockTrace{locks: strongLocks(end, standing)}
	var wait int64
	var held map[string][]string
	noted, locked := false, false
	if _, err := pgx.ForEachRow(rows, []any{&wait, &held}, func() error {
		if locked {
			return nil
		}
		if locked = len(strongLocks(held, standing)) > 0; !locked || !noted {
			trace.wait = time.Duration(wait) * time.Millisecond
		}
		trace.worked = trace.worked || held != nil && !locked
		held, noted = nil, true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return trace
}

// behind runs sql while another connection holds name in mode.
func (p lockProbe) behind(t *testing.T, sql, name, mode string, trace lockTrace, standing map[string]standingRelation) []string {
	t.Helper()
	holder, err := p.db.Pool.Begin(p.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.WithoutCancel(p.ctx)) })
	defer release()
	relation := pgx.Identifier{"public", name}.Sanitize()
	if _, err := holder.Exec(p.ctx, "lock table "+relation+" in "+mode+" mode"); err != nil {
		t.Fatalf("hold %s: %v", name, err)
	}
	pid := int32(p.runner.PgConn().PID())
	tx := p.begin(t)
	defer func() { _ = tx.Rollback(context.WithoutCancel(p.ctx)) }()
	done := make(chan error, 1)
	go func() {
		_, err := tx.Exec(p.ctx, sql)
		done <- err
	}()
	var ended error
	waited := testwait.Until(t, "a migration to wait for "+name+" or to end", func() (bool, bool) {
		select {
		case ended = <-done:
			return false, true
		default:
		}
		var waits bool
		if err := p.db.Pool.QueryRow(p.ctx, `select exists (select from pg_locks where pid = $1 and not granted and relation = $2::regclass)`,
			pid, relation).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	granted, err := p.granted(pid)
	if err != nil {
		t.Fatal(err)
	}
	held := slices.Sorted(maps.Keys(strongLocks(granted, standing)))
	holding := strings.Join(held[:min(len(held), 5)], ", ")
	if more := len(held) - 5; more > 0 {
		holding += fmt.Sprintf(" and %d more", more)
	}
	if waited {
		release()
		ended = testwait.Receive(t, "a migration to end after "+name+" was free", done)
	}
	refused := ReadSQLState(ended).Is("55P03") && strings.Contains(ended.Error(), "could not obtain lock")
	beside := fmt.Sprintf("while another connection holds %s in %s mode", name, mode)
	switch several := trace.several(standing); {
	case waited && holding != "":
		return []string{fmt.Sprintf("waits for %s while it holds %s", name, holding)}
	case several && !refused:
		return []string{fmt.Sprintf("is not refused at once %s, one of the %d relations that it locks: it waited %t and ended with %v", beside, len(trace.locks), waited, ended)}
	case several && holding != "":
		return []string{fmt.Sprintf("holds %s after it was refused %s", holding, name)}
	case !several && refused:
		return []string{fmt.Sprintf("is refused at once %s, the one relation that it locks, want it to wait", beside)}
	case !several && ended != nil && !ReadSQLState(ended).Is("55P03"):
		return []string{fmt.Sprintf("ended with %v after it waited for %s", ended, name)}
	}
	return nil
}

func (p lockProbe) granted(pid int32) (map[string][]string, error) {
	rows, err := p.db.Pool.Query(p.ctx, `select c.relname, l.mode from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v')`, pid)
	if err != nil {
		return nil, err
	}
	locks := map[string][]string{}
	var name, mode string
	_, err = pgx.ForEachRow(rows, []any{&name, &mode}, func() error {
		locks[name] = append(locks[name], mode)
		return nil
	})
	return locks, err
}

// TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce runs files of each kind through the probe that judges the
// migrations.
func TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	if _, err := db.Pool.Exec(ctx, `
		create table comments (a text); create table quiet (a text); create table quiet_too (a text); create table quiet_third (a text); create view seen as select a from quiet;
		create table meaning_vectors (a text) partition by list (a); create table meaning_vectors_default partition of meaning_vectors default;`); err != nil {
		t.Fatal(err)
	}
	runner, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close(ctx)
	probe := newLockProbe(t, ctx, db, runner, nil)
	probe.locks = probe.granted
	standing := readStandingRelations(t, ctx, db)
	for _, test := range []struct{ name, sql, want string }{
		{"no lock", `create table fresh (a text); alter table fresh add column b text`, ""},
		{"one, 3 s", `set local lock_timeout = '3s'; alter table comments add column b text`, ""},
		{"a view, 3 s", `set local lock_timeout = '3s'; alter view seen set (security_invoker = on)`, ""},
		{"one, the runner's 5 s", `alter table comments add column b text`, "asks for comments under a lock_timeout of 5s"},
		{"one, bounded too late", `alter table comments add column b text; set local lock_timeout = '3s'; alter table comments add column c text`, "asks for comments under a lock_timeout of 5s"},
		{"one, locked by hand", `set local lock_timeout = '3s'; lock table comments in access exclusive mode; alter table comments add column b text`, ""},
		{"one, first weak and then strong", `set local lock_timeout = '3s'; lock table comments in share row exclusive mode; alter table comments add column b text`, "waits for comments while it holds comments"},
		{"one, not waited for", `lock table comments in access exclusive mode nowait; alter table comments add column b text`, "is refused at once while another connection holds comments in row exclusive mode"},
		{"several, each waited for", `set local lock_timeout = '3s'; alter table quiet add column b text; alter table quiet_too add column b text`, "waits for quiet_too while it holds quiet"},
		{"several at once", `lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text; alter table quiet_too add column b text`, ""},
		{"several at once, behind a command", `create table fresh (a text); lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet add column b text`, "runs a command before it asks for the 2 relations"},
		{"several, one behind the others", `lock table quiet in access exclusive mode nowait; alter table quiet add column b text; alter table quiet_too add column b text`, "waits for quiet_too while it holds quiet"},
		{"the first and the third at once, the second waited for", `set local lock_timeout = '3s'; lock table quiet, quiet_too in access exclusive mode nowait; alter table quiet_third add column b text; alter table quiet add column b text`, "waits for quiet_third while it holds quiet, quiet_too"},
		{"several at once, a stronger lock later", `lock table quiet, quiet_too in share row exclusive mode nowait; create table fresh (a text); alter table quiet add column b text`, "waits for quiet while it holds quiet, quiet_too"},
		{"a busy table's reads beside others", `lock table comments, quiet in access exclusive mode nowait; alter table quiet add column b text`, "stops the reads of the busy table comments"},
		{"a busy table's saves beside others", `lock table comments, quiet in share row exclusive mode nowait`, ""},
		{"a partitioned table at once", `lock table meaning_vectors in access exclusive mode nowait; alter table meaning_vectors add column b text`, ""},
		{"a partitioned table, waited for", `set local lock_timeout = '3s'; alter table meaning_vectors add column b text`, "waits for meaning_vectors_default while it holds meaning_vectors"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := strings.Join(probe.failures(t, test.sql, standing), "\n")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Fatalf("the probe says %q, want %q", got, test.want)
			}
		})
	}
}

// heldRelationLockErrors names the held relations that a transaction with these locks may not take ACCESS EXCLUSIVE on:
// all of them, or, for a migration that may hold one alone, those that it took beside another existing relation.
func heldRelationLockErrors(locks map[string][]string, existing, held map[string]bool, alone bool) []string {
	var relations int
	var taken []string
	for relation, modes := range locks {
		if !existing[relation] {
			continue
		}
		relations++
		if held[relation] && slices.Contains(modes, "AccessExclusiveLock") {
			taken = append(taken, relation)
		}
	}
	if alone && relations == 1 {
		return nil
	}
	slices.Sort(taken)
	return taken
}

// TestHeldRelationLockRuleAllowsOnlyOneExistingRelation: a migration that the list names may hold one held relation while
// it touches no other relation that stood before it.
func TestHeldRelationLockRuleAllowsOnlyOneExistingRelation(t *testing.T) {
	t.Parallel()
	existing := map[string]bool{"comments": true, "messages": true}
	held := map[string]bool{"comments": true}
	for _, test := range []struct {
		name        string
		locks       map[string][]string
		named, bare []string
	}{
		{"held alone", map[string][]string{"comments": {"AccessExclusiveLock"}}, nil, []string{"comments"}},
		{"held beside new table", map[string][]string{"comments": {"AccessExclusiveLock"}, "new_table": {"AccessExclusiveLock"}}, nil, []string{"comments"}},
		{"held beside existing read", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"AccessShareLock"}}, []string{"comments"}, []string{"comments"}},
		{"held beside existing write", map[string][]string{"comments": {"AccessExclusiveLock"}, "messages": {"ShareRowExclusiveLock"}}, []string{"comments"}, []string{"comments"}},
		{"trigger beside existing read", map[string][]string{"comments": {"ShareRowExclusiveLock"}, "messages": {"AccessShareLock"}}, nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := heldRelationLockErrors(test.locks, existing, held, true); !slices.Equal(got, test.named) {
				t.Errorf("named in the list, the held-relation violations = %v, want %v", got, test.named)
			}
			if got := heldRelationLockErrors(test.locks, existing, held, false); !slices.Equal(got, test.bare) {
				t.Errorf("not named in the list, the held-relation violations = %v, want %v", got, test.bare)
			}
		})
	}
}

// readHeldAloneMigrations reads the stems of the migrations that may take ACCESS EXCLUSIVE on one held relation.
func readHeldAloneMigrations(t *testing.T) map[string]bool {
	t.Helper()
	listed, err := os.ReadFile("testdata/held_alone_migrations.txt")
	if err != nil {
		t.Fatal(err)
	}
	stems := map[string]bool{}
	for line := range strings.Lines(string(listed)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			stems[line] = false
		}
	}
	return stems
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

// olderFixtureKeeps requires both an accepted historical name-and-checksum identity and the
// same body digest. Replaces alone also accepts SQL rewrites, which the lock test must check.
func olderFixtureKeeps(m pgmigrate.Migration, older, olderBodies map[string]string) bool {
	oldSum, ok := older[m.Name]
	oldIdentity := pgmigrate.Identity{Name: m.Name, Checksum: oldSum}
	return ok && (oldIdentity == m.Identity() || slices.Contains(m.Replaces, oldIdentity)) &&
		migrationBodyChecksum(m.SQL) == olderBodies[m.Name]
}

// migrationBodyChecksum removes only initial blank lines and ordinary whole-line -- comments.
// It retains pgmigrate: directives and every byte after the preamble, including internal comments
// and quoted contents. WithoutComments and Statements treat outer dollar quotes as SQL bodies
// and can erase literal differences, so neither is suitable here. The companion fixture's header
// records the same algorithm for regeneration from the verified historical files.
func migrationBodyChecksum(text string) string {
	const sqlSpace = " \t\r\v\f"
	var directives strings.Builder
	for text != "" {
		line, rest, newline := strings.Cut(text, "\n")
		// A CR before the line's final byte can expose SQL after a -- comment.
		if cr := strings.IndexByte(line, '\r'); cr >= 0 && cr < len(line)-1 {
			break
		}
		trimmed := strings.Trim(line, sqlSpace)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			break
		}
		if strings.HasPrefix(strings.Trim(strings.TrimPrefix(trimmed, "--"), sqlSpace), "pgmigrate:") {
			directives.WriteString(line)
			if newline {
				directives.WriteByte('\n')
			}
		}
		text = rest
	}
	if directives.Len() == 0 {
		return pgmigrate.Checksum([]byte(text))
	}
	directives.WriteString(text)
	return pgmigrate.Checksum([]byte(directives.String()))
}

// TestMigrationLockFixtureKeepsSQLChangesPending checks the same predicate the lock test uses,
// loading edited migration files without a database.
func TestMigrationLockFixtureKeepsSQLChangesPending(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		// old is the older release's file of the version, "" where it held none.
		old string
		// now is this change's file, given the replaces line that declares old's identity.
		now func(accepting string) string
		// kept says the fixture keeps the file; the lock test applies it as pending otherwise.
		kept bool
	}{
		{
			name: "20260101000001_unchanged.up.sql",
			old:  "-- Creates the table.\ncreate table unchanged (id int);\n",
			now:  func(string) string { return "-- Creates the table.\ncreate table unchanged (id int);\n" },
			kept: true,
		},
		{
			name: "20260101000002_header_edit.up.sql",
			old:  "-- Creates the table.\ncreate table header_edit (id int);\n",
			now: func(accepting string) string {
				return "\n-- Creates the table the reader reads.\n" + accepting + "\ncreate table header_edit (id int);\n"
			},
			kept: true,
		},
		{
			// Its replaces line names a text the older release did not hold.
			name: "20260101000003_wrong_identity.up.sql",
			old:  "-- Creates the table.\ncreate table wrong_identity (id int);\n",
			now: func(string) string {
				return "-- Creates the table the reader reads.\n" +
					"-- replaces: 20260101000003_wrong_identity.up.sql sha256:" + pgmigrate.Checksum([]byte("another text")) + "\n" +
					"create table wrong_identity (id int);\n"
			},
		},
		{
			name: "20260101000004_rewrite.up.sql",
			old:  "create table rewrite (id int);\n",
			now:  func(accepting string) string { return accepting + "create table rewrite (id bigint);\n" },
		},
		{
			// A comment after the preamble is part of the SQL.
			name: "20260101000005_inner_comment.up.sql",
			old:  "create table inner_comment (\n  id int -- the key\n);\n",
			now: func(accepting string) string {
				return accepting + "create table inner_comment (\n  id int -- the row's key\n);\n"
			},
		},
		{
			name: "20260101000006_dollar_quote.up.sql",
			old:  "select $x$-- old$x$;",
			now:  func(accepting string) string { return accepting + "select $x$-- new$x$;" },
		},
		{
			name: "20260101000007_string_space.up.sql",
			old:  "select 'a b';",
			now:  func(accepting string) string { return accepting + "select 'a  b';" },
		},
		{
			name: "20260101000008_identifier_space.up.sql",
			old:  `create table "a b" (id int);`,
			now:  func(accepting string) string { return accepting + `create table "a  b" (id int);` },
		},
		{
			name: "20260101000009_directive_added.up.sql",
			old:  "create index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n" + accepting + "create index concurrently x on y(z);"
			},
		},
		{
			// The directive is part of both bodies, and the comments after it are the preamble's.
			name: "20260101000010_directive_header_edit.up.sql",
			old:  "-- pgmigrate:non-transactional\n-- Builds the index.\ncreate index concurrently x on y(z);",
			now: func(accepting string) string {
				return "-- pgmigrate:non-transactional\n-- Builds the index the reader needs.\n" + accepting +
					"create index concurrently x on y(z);"
			},
			kept: true,
		},
		{
			name: "20260101000011_new_version.up.sql",
			now:  func(string) string { return "create table new_version (id int);\n" },
		},
		{
			// A matching checksum under another name is not the manifest's full identity.
			name: "20260101000012_wrong_name.up.sql",
			old:  "create table wrong_name (id int);\n",
			now: func(accepting string) string {
				return strings.Replace(accepting, "_wrong_name.up.sql", "_other_name.up.sql", 1) +
					"create table wrong_name (id int);\n"
			},
		},
		{
			// The unchanged old SQL follows the extra SQL, so dropping the CR line hides the rewrite.
			name: "20260101000013_cr_header_sql.up.sql",
			old:  "select 1;\n",
			now: func(accepting string) string {
				return accepting + "-- header\ralter table projects add column example text;\nselect 1;\n"
			},
		},
		{
			name: "20260101000014_crlf_header_edit.up.sql",
			old:  "-- Original header.\r\nselect 1;\n",
			now: func(accepting string) string {
				return accepting + "\r\n-- Edited header.\r\nselect 1;\n"
			},
			kept: true,
		},
	}

	files := fstest.MapFS{}
	older := map[string]string{}
	olderBodies := map[string]string{}
	kept := map[string]bool{}
	for _, row := range rows {
		oldIdentity := pgmigrate.Identity{Name: row.name, Checksum: pgmigrate.Checksum([]byte(row.old))}
		files["migrations/"+row.name] = &fstest.MapFile{Data: []byte(row.now("-- replaces: " + oldIdentity.String() + "\n"))}
		if row.old != "" {
			older[row.name] = oldIdentity.Checksum
			olderBodies[row.name] = migrationBodyChecksum(row.old)
		}
		kept[row.name] = row.kept
	}
	migrations, err := pgmigrate.LoadBuilt(files, "migrations")
	if err != nil {
		t.Fatalf("load the edited files: %v", err)
	}
	if len(migrations) != len(rows) {
		t.Fatalf("loaded %d migrations of %d files", len(migrations), len(rows))
	}
	for _, m := range migrations {
		if got := olderFixtureKeeps(m, older, olderBodies); got != kept[m.Name] {
			t.Errorf("the fixture keeps %s: %v, want %v", m.Name, got, kept[m.Name])
		}
	}
}

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)
