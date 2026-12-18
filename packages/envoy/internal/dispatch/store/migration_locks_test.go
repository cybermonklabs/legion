package store

import (
	"context"
	"fmt"
	"os"
	"regexp"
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
// but for a correction of comments alone that commentCorrections names, and applies each selected
// migration in version order over a fresh store that ran every other embedded migration, as a
// deployed database of the older release meets them as pending. It
// reads from pg_locks every lock each migration's connection holds on a table or view that
// existed before this change's migrations ran, and it logs every lock above ACCESS SHARE. No
// migration of this change takes ACCESS EXCLUSIVE on a relation of the held list, the 28 tables
// that long reads hold. The held list is this test's own rule. Each of this change's migrations
// has an exact list of locks above ACCESS SHARE; a later migration added to migrations/ enters the
// selected set without an edit to this test and is held to the held-list check. The two
// restatements' ACCESS EXCLUSIVE on graph_edges is the one such lock, and the held list admits it,
// because a sample of the production database's locks found graph_edges with no holder in 66.5% of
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

	// corrected is each embedded migration a database of the older release has applied though its
	// file's text differs from the one the fixture lists: a correction of comments alone.
	corrected := commentCorrectedMigrations(t, older, embeddedByName)

	// allMigrations is in version order, so pending keeps that order.
	var pending []pgmigrate.Migration
	var pendingStems []string
	pendingSet := map[string]bool{}
	for _, m := range allMigrations {
		oldSum, ok := older[m.Name]
		if ok && (oldSum == m.Checksum || corrected[m.Name]) {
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

	// heldRelations is the held list, this test's own rule: the 28 tables that long reads hold, on
	// which this test refuses an ACCESS EXCLUSIVE lock.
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

	checkLocks := func(name string, locks, wantAbove map[string][]string, hasWant bool) {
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

		if !m.NonTransactional {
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
			checkLocks(m.Name, locks, wantAbove, hasWant)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", m.Name, err)
			}
			continue
		}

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
		checkLocks(m.Name, observed, wantAbove, hasWant)
	}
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

// commentCorrections names each file identity testdata/older_migrations.txt lists whose embedded
// file a later change edited in its comments alone, with the sha256 (pgmigrate.Checksum) of the
// listed text's statements (pgmigrate.Statements), joined by line feeds. A database of the older
// release recorded that identity and applied that text, and the runner applies the edited file
// nowhere its version is recorded, so the test prepares such a migration with the rest rather than
// select it: selected, it would be left out of the preparation, and the later migrations that build
// on its schema would find nothing to build on. An entry's statements digest is read from the text
// the fixture lists, at the commit its header names (git show <commit>:<path>).
var commentCorrections = map[pgmigrate.Identity]string{
	// Its rollback comment printed the drops and the delete of
	// 20261125125702_after_merge_states.down.sql as separate statements to copy (INFRA-7885).
	{Name: "20261125125702_after_merge_states.up.sql", Checksum: "a8befc85b8bc53b6679e2d6f7829ca99018c6492df49baeaeaf04facbd61bd1c"}: "475c93dcd200678aba3b7166b51d5c7ec246799f96edcab295d4228f1edcec10",
}

// commentCorrectedMigrations answers the names of the embedded files commentCorrections names. It
// fails the test on an entry that does not hold: the fixture must list the entry's identity, so a
// database of the older release recorded it; the embedded file must differ from that text; the
// runner must accept that database's row, the identity with that text applied, against the file
// (pgmigrate.Reconcile), as the file's replaces line makes it; and the file's statements must be
// the listed text's, so the edit changed comments alone.
func commentCorrectedMigrations(t *testing.T, older map[string]string, embedded map[string]pgmigrate.Migration) map[string]bool {
	t.Helper()
	corrected := make(map[string]bool, len(commentCorrections))
	for listed, statementsSum := range commentCorrections {
		if older[listed.Name] != listed.Checksum {
			t.Fatalf("commentCorrections names %s, which testdata/older_migrations.txt does not list", listed)
		}
		m, ok := embedded[listed.Name]
		if !ok {
			t.Fatalf("commentCorrections names %s, whose file migrations/ does not hold", listed)
		}
		if m.Checksum == listed.Checksum {
			t.Fatalf("commentCorrections names %s, which migrations/ holds unedited", listed)
		}
		applied := pgmigrate.Recorded{Version: m.Version, Identity: listed, Applied: listed.Checksum}
		if _, err := pgmigrate.Reconcile([]pgmigrate.Migration{m}, []pgmigrate.Recorded{applied}); err != nil {
			t.Fatalf("commentCorrections names %s, and the runner refuses a database that applied it against %s: %v", listed, m.Identity(), err)
		}
		if got := pgmigrate.Checksum([]byte(strings.Join(pgmigrate.Statements(m.SQL), "\n"))); got != statementsSum {
			t.Fatalf("commentCorrections names %s, whose statements hash to %s, and %s's hash to %s: its edit changed more than comments", listed, statementsSum, m.Name, got)
		}
		corrected[m.Name] = true
	}
	return corrected
}

// droppedConcurrentIndex reads the index a marked migration's DROP INDEX CONCURRENTLY names.
var droppedConcurrentIndex = regexp.MustCompile(`(?is)\bdrop\s+index\s+concurrently\s+if\s+exists\s+([\w."]+)`)
