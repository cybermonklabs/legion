package store

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation reads the older release's
// up-migration identities from testdata/older_migrations.txt and body digests from
// testdata/older_migration_bodies.txt. It keeps a migration in the initial fixture only when
// olderFixtureKeeps accepts both its historical identity and body digest. It applies every other
// embedded migration in version order over that fixture, keeping SQL rewrites under the same
// lock checks as new versions. It reads from pg_locks every lock each migration's connection
// holds on a table or view that
// existed before this change's migrations ran, and it logs every lock above ACCESS SHARE. No
// migration of this change takes ACCESS EXCLUSIVE on a relation of the held list, the 28 tables
// that long reads hold, but a migration that only gives that one table row security: one whose
// every statement, read from its own SQL (rowSecurityTableOf), is `alter table <t> enable row level
// security`, `create policy … on <t>` or `alter policy … on <t>`, each naming the one held table t
// the lock is on; or a key migration that only keys that one table (keyMigrationTableOf): where it
// adds a foreign key, its own `set local lock_timeout = '500ms'` and its parent's `lock table … in
// share row exclusive mode`, then `alter table <t> add column … text`, its key trigger, and foreign
// keys from <t> added not valid, whose column add takes ACCESS EXCLUSIVE on t for a catalog write.
// The admission is safe because it is one table per migration: such a migration holds no other
// table's ACCESS EXCLUSIVE lock while it waits, it waits for its parent before it takes its own
// table's lock, and its own 500 ms bound, shorter than Postgres's deadlock_timeout, which a
// migration that adds a foreign key sets first and which bounds each of its waits, its own
// table's included, makes it the side that gives up in any cycle with a request that takes the
// two tables in the other order (readKeyMigration). A key migration that adds no foreign key waits
// under pgmigrate.LockTimeout, which it cannot raise. A wait that times out is tried again within
// the run's retry budget (pgmigrate.LockTimeoutRetryBudget), so a long read on the table stalls
// the requests queued behind it for one bounded wait at a time and no other table's requests at
// all, but the parent's writes for at most 500 ms. A migration of any other shape, or
// one that names a second table, keeps the refusal. The
// held list is this test's own rule. Each of this change's migrations that wantAboveAccessRead
// names has an exact list of locks above ACCESS SHARE; a later migration added to migrations/
// enters the selected set without an edit to this test and is held to the
// held-list check. The held list leaves out graph_edges, on which the three restatements take
// ACCESS EXCLUSIVE, because a sample of the production database's locks found graph_edges with no
// holder in 66.5% of samples, with gaps up to 9.2 s.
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
		// Adding the nullable token_write takes duty_holds' ACCESS EXCLUSIVE for the catalog write
		// alone. duty_holds is no held relation: the transactions that read it, the text-versions
		// fill's batch and the outbox's role-expiry check, are short, and each attempt's wait for the
		// lock is bounded by pgmigrate's LockTimeout (the migration's comment names what that wait
		// costs).
		"20261222023259_duty_holds_token_write": {
			"duty_holds": {"AccessExclusiveLock"},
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
	// which this test refuses an ACCESS EXCLUSIVE lock to every migration but one that only gives
	// that one table row security (rowSecurityTableOf). Row security cannot be enabled, nor a policy
	// made or altered, without that lock, so each held table's row security is a migration of its
	// own: it holds no other table's lock while it waits for this one, the runner bounds that wait by
	// pgmigrate.LockTimeout, and a wait that times out is tried again within the run's retry budget.
	// One migration for several tables would hold the earlier tables' locks while it waited for the
	// next, and stays refused.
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

	// checkLocks holds a migration's locks to the held list and, where hasWant, to wantAbove.
	// rowSecurityTable is the one table the migration only gives row security (rowSecurityTableOf),
	// or empty, and is the one held relation on which its ACCESS EXCLUSIVE is admitted.
	checkLocks := func(name string, locks, wantAbove map[string][]string, hasWant bool, rowSecurityTable string) {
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
					if rel == rowSecurityTable {
						t.Logf("%s takes AccessExclusiveLock on %s, a relation of the held list, as a migration that only gives that one table row security",
							name, rel)
					} else {
						t.Errorf("%s took AccessExclusiveLock on %s, a relation of the held list, and is not a migration that only gives that one table row security",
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
		rowSecurityTable := cmp.Or(rowSecurityTableOf(m.SQL), keyMigrationTableOf(m.SQL))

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
			checkLocks(m.Name, locks, wantAbove, hasWant, rowSecurityTable)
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
		checkLocks(m.Name, observed, wantAbove, hasWant, rowSecurityTable)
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

// rowSecurityIdentifier is one SQL identifier as a migration writes it: unquoted, or in double
// quotes with each quote inside it doubled.
const rowSecurityIdentifier = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")+")`

// rowSecurityStatements are the statement forms that give one table row security, each matched
// against a whole statement as pgmigrate.Statements answers it (trimmed, its comments blanked):
// `alter table [only] <t> enable row level security`, and `create policy <name> on <t> …` or `alter policy
// <name> on <t> …` with any clauses after the table. Group 1 is the table's schema, empty where the
// statement names none, and group 2 the table.
var rowSecurityStatements = []*regexp.Regexp{
	regexp.MustCompile(`(?is)^alter\s+table\s+(?:only\s+)?(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+enable\s+row\s+level\s+security$`),
	regexp.MustCompile(`(?is)^(?:create|alter)\s+policy\s+` + rowSecurityIdentifier + `\s+on\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)(?:\s.*)?$`),
}

// rowSecurityTableOf answers the one table that the migration whose text is sql only gives row
// security, or empty where it is not such a migration. It is one where every statement of sql
// (pgmigrate.Statements, which splits at the semicolons outside literals and comments) is one of
// rowSecurityStatements and every one names the same table, unqualified or in schema public. A
// migration with no statement, a statement of any other form, a table of another schema, or a
// second table is none.
func rowSecurityTableOf(sql string) string {
	table := ""
	for _, statement := range pgmigrate.Statements(sql) {
		var match []string
		for _, form := range rowSecurityStatements {
			if match = form.FindStringSubmatch(statement); match != nil {
				break
			}
		}
		if match == nil {
			return ""
		}
		if match[1] != "" && foldedIdentifier(match[1]) != "public" {
			return ""
		}
		name := foldedIdentifier(match[2])
		if table != "" && name != table {
			return ""
		}
		table = name
	}
	return table
}

// keyAddColumn, keyTrigger, keyForeignKey, keyLockTimeout and keyParentLock are the five statement
// forms a key migration (`<UTC>_rls_key_<table>.up.sql`, "How every slice runs", item 15) may hold,
// each matched against a whole statement as pgmigrate.Statements answers it; but for
// keyLockTimeout, which names no table, group 1 is the table's schema (empty where the statement
// names none) and group 2 the table:
//
//   - `alter table <t> add column <name> text`, or `text[]`, or `text not null default
//     'deployment'`, with no other default and no constraint;
//   - `create trigger <t>_keys before insert [or update [of <columns>]] on <t> for each row
//     execute function dispatch_keys_<…>(<column names>)`, whose groups differ: 1 the trigger's
//     schema, 2 the trigger, 3 the table's schema, 4 the table, 5 the function's schema and 6 the
//     function;
//   - `alter table <t> add constraint <name> foreign key (<columns>) references <parent>
//     (<columns>) [on delete … | on update …] not valid`, groups 3 the columns, 4 the parent's
//     schema, 5 the parent and 6 its columns;
//   - `set local lock_timeout = '500ms'` and `lock table <parent> in share row exclusive mode`,
//     which a migration that adds a foreign key holds as its first two statements, in that order,
//     and no other migration holds at all (readKeyMigration says why).
var (
	keyAddColumn = regexp.MustCompile(`(?is)^alter\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+add\s+column\s+(` +
		rowSecurityIdentifier + `)\s+(?:(text\s*\[\s*\])|(text\s+not\s+null\s+default\s+'deployment')|text)$`)
	keyTrigger = regexp.MustCompile(`(?is)^create\s+trigger\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+before\s+insert(?:\s+or\s+update(?:\s+of\s+` +
		rowSecurityIdentifier + `(?:\s*,\s*` + rowSecurityIdentifier + `)*)?)?\s+on\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier +
		`)\s+for\s+each\s+row\s+execute\s+function\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s*\(\s*(?:'[a-z0-9_]+'(?:\s*,\s*'[a-z0-9_]+')*)?\s*\)$`)
	keyForeignKey = regexp.MustCompile(`(?is)^alter\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+add\s+constraint\s+` + rowSecurityIdentifier +
		`\s+foreign\s+key\s*\(([^()]*)\)\s+references\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s*\(([^()]*)\)` +
		`(?:\s+on\s+(?:delete|update)\s+(?:cascade|restrict|set\s+null|set\s+default|no\s+action))*\s+not\s+valid$`)
	keyLockTimeout = regexp.MustCompile(`(?is)^set\s+local\s+lock_timeout\s*(?:=|to)\s*'500ms'$`)
	keyParentLock  = regexp.MustCompile(`(?is)^lock\s+table\s+(?:(` + rowSecurityIdentifier + `)\s*\.\s*)?(` + rowSecurityIdentifier + `)\s+in\s+share\s+row\s+exclusive\s+mode$`)
	keyBroadcastTargets = regexp.MustCompile(`(?is)^alter\s+table\s+public\.broadcasts\s+add\s+column\s+target_project_keys\s+text\s*\[\s*\]\s+not\s+null\s+default\s+'\{\}'$`)
)

// keyForeignKeyTargets is each parent a key migration's foreign key may name, with the columns it
// names there: a key column main already holds and sets on every row, or one set when the parent
// row is written. A foreign key to a key column a key slice adds is refused here: it is checked on
// every later child insert, and a new child of a parent the fill has not reached would find no
// parent row with that key, so it lands in the flip slice, after its guard.
var keyForeignKeyTargets = map[string]string{
	"issues":               "key, project_key",
	"going_requests":       "id, project",
	"components":           "project_key, id",
	"legion_event_cursors": "project",
	"agent_sessions":       "id, project_key",
}

// keyDeploymentOwned is each table whose every row is the deployment's, and whose owner column a
// key migration may therefore add as `text not null default 'deployment'`: the release before it
// inserts no other owner (plan v195, "How every slice runs", item 15). On every other table such
// a default would give a row a key no parent gave it.
var keyDeploymentOwned = map[string]bool{"route_roster": true, "priority_nodes": true}

// keyStatementKind is what a statement of a key migration does.
type keyStatementKind int

const (
	// keyColumnAdded adds the table's key column, keyTriggerMade makes its key trigger,
	// keyForeignKeyAdded adds a foreign key to a parent's own key columns, keyLockTimeoutSet sets
	// the migration's own 500 ms lock_timeout, and keyParentLocked takes that parent's SHARE ROW
	// EXCLUSIVE.
	keyColumnAdded keyStatementKind = iota
	keyTriggerMade
	keyForeignKeyAdded
	keyLockTimeoutSet
	keyParentLocked
)

// keyStatement is one statement of a key migration as keyStatementOf reads it: the table it acts
// on, which is the parent for a lock, none for the lock timeout and the child for every other kind;
// what it does; and, for a foreign key, the parent it references, empty in every other kind.
type keyStatement struct {
	table  string
	kind   keyStatementKind
	parent string
}

// keyStatementOf reads statement as a statement of a key migration, and answers why it is no such
// statement where it is none.
func keyStatementOf(statement string) (read keyStatement, problem string) {
	inPublic := func(schema string) bool { return schema == "" || foldedIdentifier(schema) == "public" }
	if keyBroadcastTargets.MatchString(statement) {
		return keyStatement{table: "broadcasts", kind: keyColumnAdded}, ""
	}
	if match := keyAddColumn.FindStringSubmatch(statement); match != nil {
		table, column := foldedIdentifier(match[2]), foldedIdentifier(match[3])
		deploymentDefault := match[5] != ""
		switch {
		case !inPublic(match[1]):
			return keyStatement{}, "it adds a column to a table of schema " + foldedIdentifier(match[1])
		case deploymentDefault && !keyDeploymentOwned[table]:
			return keyStatement{}, "it adds " + column + " with the default 'deployment' to " + table +
				", which is no table whose every row is the deployment's (route_roster, priority_nodes): a column with a default rewrites no row here, but a key with a value the release before did not write is a key no parent gives"
		case deploymentDefault && column != "owner":
			return keyStatement{}, "it adds " + column + ", not owner, with the default 'deployment'"
		}
		return keyStatement{table: table, kind: keyColumnAdded}, ""
	}
	if match := keyTrigger.FindStringSubmatch(statement); match != nil {
		table := foldedIdentifier(match[4])
		switch {
		case !inPublic(match[1]) || !inPublic(match[3]):
			return keyStatement{}, "its trigger is on a table of another schema"
		case foldedIdentifier(match[2]) != table+"_keys":
			return keyStatement{}, fmt.Sprintf("its trigger is named %s, not %s_keys", foldedIdentifier(match[2]), table)
		case !inPublic(match[5]) || !strings.HasPrefix(foldedIdentifier(match[6]), "dispatch_keys_"):
			return keyStatement{}, "its trigger runs " + foldedIdentifier(match[6]) + ", which is no key trigger function (public.dispatch_keys_*)"
		}
		return keyStatement{table: table, kind: keyTriggerMade}, ""
	}
	if match := keyForeignKey.FindStringSubmatch(statement); match != nil {
		parent := foldedIdentifier(match[5])
		want, known := keyForeignKeyTargets[parent]
		switch {
		case !inPublic(match[1]) || !inPublic(match[4]):
			return keyStatement{}, "its foreign key is between tables of another schema"
		case !known || keyColumnList(match[6]) != want:
			return keyStatement{}, fmt.Sprintf("its foreign key names %s (%s), which is no key column main holds; a foreign key to a key column a key slice adds lands in the flip slice",
				parent, keyColumnList(match[6]))
		}
		return keyStatement{table: foldedIdentifier(match[2]), kind: keyForeignKeyAdded, parent: parent}, ""
	}
	if match := keyParentLock.FindStringSubmatch(statement); match != nil {
		parent := foldedIdentifier(match[2])
		switch {
		case !inPublic(match[1]):
			return keyStatement{}, "it locks a table of schema " + foldedIdentifier(match[1])
		case keyForeignKeyTargets[parent] == "":
			return keyStatement{}, "it locks " + parent + ", which is no parent a key migration's foreign key may name"
		}
		return keyStatement{table: parent, kind: keyParentLocked}, ""
	}
	if keyLockTimeout.MatchString(statement) {
		return keyStatement{kind: keyLockTimeoutSet}, ""
	}
	return keyStatement{}, "it is none of `alter table … add column … text`, `create trigger <table>_keys before insert … execute function dispatch_keys_…(…)`, `alter table … add constraint … foreign key … not valid`, `set local lock_timeout = '500ms'` and `lock table <parent> in share row exclusive mode`"
}

// keyColumnList is a column list as a migration writes it, each column folded, joined by ", ".
func keyColumnList(list string) string {
	var columns []string
	for column := range strings.SplitSeq(list, ",") {
		columns = append(columns, foldedIdentifier(strings.TrimSpace(column)))
	}
	return strings.Join(columns, ", ")
}

// readKeyMigration reads statements as one key migration's: the one table they key, whether one of
// them adds its key column, and a problem line for each statement that is no key statement, that
// keys another table, or that breaks the lock order. A migration of the shape answers no problem.
//
// The lock order: a migration that adds a foreign key takes its own table's lock (ACCESS EXCLUSIVE
// for a column add, SHARE ROW EXCLUSIVE for the key itself) and SHARE ROW EXCLUSIVE on the parent.
// Requests take the two tables in both orders: an issue create writes the issue and then its
// children, and a handoff inserts its row and then its event updates the issue. No lock order can
// prevent both cycles. The migration sets its own `lock_timeout` of 500 ms in its first statement,
// shorter than PostgreSQL's default 1 s deadlock timeout, so in a cycle it gives up first
// (55P03, nothing applied), the request goes on, and the runner tries the migration again within
// its retry budget, as 0066 does; and it takes the parent's lock in its second statement, before
// any statement of its own table, so it waits for the parent holding no table's lock but the
// runner's first lock, which is SHARE UPDATE EXCLUSIVE and which no read or write of a row waits
// on (pgmigrate.FirstLockTables, taken for the parent already because the foreign key references
// it). The timeout also bounds each stall of the parent's writes behind the migration to 500 ms. A
// migration that adds no foreign key takes neither: it waits for nothing but its own table, under
// the runner's own bound.
func readKeyMigration(statements []string) (table string, addsColumn bool, problems []string) {
	timedOut := false
	locked, referenced := map[string]bool{}, map[string]bool{}
	for index, statement := range statements {
		read, problem := keyStatementOf(statement)
		switch {
		case problem != "":
			problems = append(problems, fmt.Sprintf("%q: %s", statement, problem))
			continue
		case read.kind == keyLockTimeoutSet:
			if index > 0 {
				problems = append(problems, fmt.Sprintf("%q is its statement %d and not its first, so the statements before it wait under the runner's 5 s bound, past Postgres's deadlock_timeout",
					statement, index+1))
			}
			timedOut = true
			continue
		case read.kind == keyParentLocked:
			if index != 1 || !timedOut {
				problems = append(problems, fmt.Sprintf("%q is its statement %d, not its second after `set local lock_timeout = '500ms'`, so the migration would wait for %s holding its own table's lock or past Postgres's deadlock_timeout",
					statement, index+1, read.table))
			}
			locked[read.table] = true
			continue
		case read.kind == keyForeignKeyAdded:
			referenced[read.parent] = true
			if !locked[read.parent] || !timedOut {
				problems = append(problems, fmt.Sprintf("%q adds a foreign key to %s, which no first statements `set local lock_timeout = '500ms'` and `lock table public.%s in share row exclusive mode` prepare, so a cycle with a request that takes the two tables in the other order ends in a deadlock (40P01), which the runner does not retry",
					statement, read.parent, read.parent))
			}
		}
		if table != "" && read.table != table {
			problems = append(problems, fmt.Sprintf("%q is on the table %s, where the migration's statements before it are on %s", statement, read.table, table))
			continue
		}
		table = read.table
		addsColumn = addsColumn || read.kind == keyColumnAdded
	}
	for parent := range locked {
		if !referenced[parent] {
			problems = append(problems, fmt.Sprintf("it locks %s, which no foreign key of it references", parent))
		}
	}
	if timedOut && len(referenced) == 0 {
		problems = append(problems, "it sets a lock timeout of its own and adds no foreign key, so it waits for no parent")
	}
	return table, addsColumn, problems
}

// keyMigrationTableOf answers the one table that the migration whose text is sql only keys, or
// empty where it is not such a migration: one readKeyMigration reads with no problem.
func keyMigrationTableOf(sql string) string {
	table, _, problems := readKeyMigration(pgmigrate.Statements(sql))
	if len(problems) > 0 {
		return ""
	}
	return table
}

// foldedIdentifier is an identifier as Postgres reads it: an unquoted one lower-cased, a quoted one
// without its quotes and with each doubled quote made one.
func foldedIdentifier(identifier string) string {
	if strings.HasPrefix(identifier, `"`) {
		return strings.ReplaceAll(identifier[1:len(identifier)-1], `""`, `"`)
	}
	return strings.ToLower(identifier)
}

// TestTheRowSecurityShapeIsOneTablesRowSecurityAlone holds rowSecurityTableOf, the shape on which
// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation admits ACCESS EXCLUSIVE on a
// held table, to the one table a migration only gives row security: a migration of slice 1a's
// shape, with its header comment, answers its table, and every other shape answers none, each row
// naming the one thing that makes it other.
//
// Negative controls: rowSecurityTableOf's check that every statement names the same table removed
// fails the row "a second table"; the `$` that ends the enable form removed fails the row "an alter
// with a second action"; the schema check removed fails the row "a table of another schema".
func TestTheRowSecurityShapeIsOneTablesRowSecurityAlone(t *testing.T) {
	t.Parallel()
	const policies = `create policy viewer on public.issues for all to dispatch_app
	using (public.dispatch_rule_p(project_key))
	with check (public.dispatch_rule_p(project_key));
create policy other_roles on public.issues for all to public
	using (not public.dispatch_request_role())
	with check (not public.dispatch_request_role());
create policy limited_reader on public.issues as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_p(project_key));
`
	const enable = "alter table public.issues enable row level security;\n"
	for _, row := range []struct{ name, sql, want string }{
		{"slice 1a's shape with its header", "-- row security on public.issues; drop table public.asks;\n--\n" + enable + policies, "issues"},
		{"an alter of a policy", "alter policy viewer on public.issues using (true);", "issues"},
		{"an unqualified table", "alter table issues enable row level security", "issues"},
		{"a parent only", "alter table only public.issues enable row level security", "issues"},
		{"an unquoted name folded", "ALTER TABLE PUBLIC.ISSUES ENABLE ROW LEVEL SECURITY", "issues"},
		{"a quoted name kept", `alter table "public"."Is""sues" enable row level security`, `Is"sues`},
		{"a second table", enable + "create policy viewer on public.asks for all to dispatch_app using (true);", ""},
		{"another statement", enable + policies + "alter table public.issues add column zz int;", ""},
		{"an alter with a second action", "alter table public.issues enable row level security, add column zz int;", ""},
		{"forced row security", "alter table public.issues force row level security;", ""},
		{"a table of another schema", "alter table other.issues enable row level security;", ""},
		{"a lock timeout of its own", "set local lock_timeout = '16s';\n" + enable, ""},
		{"a do block", "do $$ begin alter table public.issues enable row level security; end $$;", ""},
		{"no statement", "-- alter table public.issues enable row level security;\n", ""},
	} {
		if got := rowSecurityTableOf(row.sql); got != row.want {
			t.Errorf("%s: rowSecurityTableOf = %q, want %q", row.name, got, row.want)
		}
	}
}

// TestAKeyMigrationLocksTheParentOfItsForeignKeyFirst holds readKeyMigration, the shape on which
// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation admits ACCESS EXCLUSIVE on a
// held table and which TestEveryOneTableMigrationIsItsShape holds each key migration to: a
// migration that adds a foreign key sets its own 500 ms lock_timeout in its first statement and
// locks its parent SHARE ROW EXCLUSIVE in its second, one that adds none takes neither, and each
// other shape answers no table. The rows are the controls the embedded files cannot be: every file
// holds the shape, so the rule's own failures are shown here.
func TestAKeyMigrationLocksTheParentOfItsForeignKeyFirst(t *testing.T) {
	t.Parallel()
	const (
		timeout = "set local lock_timeout = '500ms';\n"
		lock    = "lock table public.issues in share row exclusive mode;\n"
		column  = "alter table public.handoffs add column project_key text;\n"
		trigger = "create trigger handoffs_keys before insert or update of issue_key on public.handoffs\n\tfor each row execute function public.dispatch_keys_from_issue('issue_key');\n"
		key     = "alter table public.handoffs add constraint handoffs_issue_project_fkey\n\tforeign key (issue_key, project_key) references public.issues (key, project_key) on delete cascade not valid;\n"
	)
	for _, row := range []struct{ name, sql, want string }{
		{"a key migration with its timeout and its parent's lock first", timeout + lock + column + trigger + key, "handoffs"},
		{"a key migration that adds no foreign key", column + trigger, "handoffs"},
		{"the timeout left out", lock + column + trigger + key, ""},
		{"the timeout after the lock", lock + timeout + column + trigger + key, ""},
		{"a timeout of another length", "set local lock_timeout = '5s';\n" + lock + column + trigger + key, ""},
		{"a timeout without a foreign key", timeout + column + trigger, ""},
		{"the lock left out", timeout + column + trigger + key, ""},
		{"the lock after the column", timeout + column + lock + trigger + key, ""},
		{"the lock in a weaker mode", timeout + "lock table public.issues in share update exclusive mode;\n" + column + key, ""},
		{"a lock of a table no foreign key names", timeout + lock + column + trigger, ""},
		{"a lock of a table that is no parent", timeout + "lock table public.handoffs in share row exclusive mode;\n" + column + trigger + key, ""},
		{"a lock of another schema's table", timeout + "lock table other.issues in share row exclusive mode;\n" + column + key, ""},
		{"a second table", timeout + lock + column + trigger + key + "alter table public.design_gates add column project_key text;\n", ""},
		{"no statement", "-- " + column, ""},
		{"only the broadcast has the empty project target list", "alter table public.broadcasts add column target_project_keys text[] not null default '{}';", "broadcasts"},
		{"a different broadcast default", "alter table public.broadcasts add column target_project_keys text[] not null default '{PUB}';", ""},
		{"the broadcast default on another table", "alter table public.messages add column target_project_keys text[] not null default '{}';", ""},
	} {
		if got := keyMigrationTableOf(row.sql); got != row.want {
			t.Errorf("%s: keyMigrationTableOf = %q, want %q", row.name, got, row.want)
		}
	}
}

// rlsOneTableMigration is the name of a one-table row-security migration, its group 1 the table it
// names: <UTC>_row_security_<table>.up.sql.
var rlsOneTableMigration = regexp.MustCompile(`^[0-9]{14}_row_security_([a-z0-9_]+)\.up\.sql$`)

// rlsKeyMigration is the name of a key migration, its group 1 the table it names:
// <UTC>_rls_key_<table>.up.sql.
var rlsKeyMigration = regexp.MustCompile(`^[0-9]{14}_rls_key_([a-z0-9_]+)\.up\.sql$`)

// TestEveryOneTableMigrationIsItsShape: the slice line count ("How every slice runs", item 1)
// leaves out every migration named *_row_security_*.sql or *_rls_key_*.sql, so a file of either
// name holds no code. Each embedded migration named *_row_security_*.sql is
// <UTC>_row_security_<table>.up.sql and holds only the statements rowSecurityStatements reads
// (`alter table [only] … enable row level security`, `create policy … on …` and `alter policy … on …`),
// each on the table its name names, in schema public (meaning_vectors's on meaning_vectors_default
// too). Each embedded migration named *_rls_key_*.sql is <UTC>_rls_key_<table>.up.sql and holds
// only the key statements keyStatementOf reads (`alter table … add column … text`, the table's key
// trigger, foreign keys added not valid to a key column main holds, and, first of all where it adds
// one, its own `set local lock_timeout = '500ms'` and that key's parent locked `in share row
// exclusive mode`), each on the table its name
// names, a table classed in a class with policies; one that adds a column names a table of
// keyFills, whose fill keys the rows stored before it (checkKeyMigrationShape). The test holds each
// file to its shape alone, not to the tables that carry policies now: a later slice alters a
// table's policy in a second file named for that table, and a removal slice drops a table whose
// file stays. Which tables carry policies is TestEveryTableIsClassedForRowSecurity's to hold,
// against the catalog. A read that finds no file of either name fails, so the test cannot pass by
// reading none.
func TestEveryOneTableMigrationIsItsShape(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var files, keyFiles int
	for _, entry := range entries {
		name := entry.Name()
		if key, _ := path.Match("*_rls_key_*.sql", name); key {
			keyFiles++
			checkKeyMigrationShape(t, name)
			continue
		}
		if oneTable, _ := path.Match("*_row_security_*.sql", name); !oneTable {
			continue
		}
		files++
		match := rlsOneTableMigration.FindStringSubmatch(name)
		if match == nil {
			t.Errorf("%s matches *_row_security_*.sql, which the slice line count leaves out, but is not named <UTC>_row_security_<table>.up.sql", name)
			continue
		}
		table := match[1]
		tables := []string{table}
		if table == "meaning_vectors" {
			tables = append(tables, "meaning_vectors_default")
		}
		sql, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		statements := pgmigrate.Statements(string(sql))
		if len(statements) == 0 {
			t.Errorf("%s holds no statement", name)
		}
		for _, statement := range statements {
			var groups []string
			for _, form := range rowSecurityStatements {
				if groups = form.FindStringSubmatch(statement); groups != nil {
					break
				}
			}
			switch {
			case groups == nil:
				t.Errorf("%s holds %q, which is none of `alter table [only] … enable row level security`, `create policy … on …` and `alter policy … on …`", name, statement)
			case groups[1] != "" && foldedIdentifier(groups[1]) != "public":
				t.Errorf("%s holds %q, on a table of schema %s, not public", name, statement, foldedIdentifier(groups[1]))
			case !slices.Contains(tables, foldedIdentifier(groups[2])):
				t.Errorf("%s holds %q, on the table %s, where its name names %s", name, statement, foldedIdentifier(groups[2]), strings.Join(tables, " and "))
			}
		}
	}
	if files == 0 {
		t.Fatal("the embedded migrations hold no file named *_row_security_*.sql, so this test checks nothing")
	}
	if keyFiles == 0 {
		t.Fatal("the embedded migrations hold no file named *_rls_key_*.sql, so this test checks no key migration")
	}
}

// checkKeyMigrationShape holds the embedded key migration name to its shape
// (TestEveryOneTableMigrationIsItsShape), naming the file in each error.
func checkKeyMigrationShape(t *testing.T, name string) {
	t.Helper()
	match := rlsKeyMigration.FindStringSubmatch(name)
	if match == nil {
		t.Errorf("%s matches *_rls_key_*.sql, which the slice line count leaves out, but is not named <UTC>_rls_key_<table>.up.sql", name)
		return
	}
	table := match[1]
	if classed, ok := RowSecurityClasses[table]; !ok || classed.Class == RowSecurityNone {
		t.Errorf("%s names the table %s, which store.RowSecurityClasses does not put in a class with policies", name, table)
	}
	sql, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	statements := pgmigrate.Statements(string(sql))
	if len(statements) == 0 {
		t.Errorf("%s holds no statement", name)
	}
	keyed, addsColumn, problems := readKeyMigration(statements)
	for _, problem := range problems {
		t.Errorf("%s holds %s", name, problem)
	}
	if len(problems) == 0 && keyed != table {
		t.Errorf("%s keys the table %s, where its name names %s", name, keyed, table)
	}
	if addsColumn && !slices.Contains(KeyFillTables(), table) {
		t.Errorf("%s adds a key column to %s, which no fill of store's keyFills keys, so its rows stored before it would stay unkeyed", name, table)
	}
}
