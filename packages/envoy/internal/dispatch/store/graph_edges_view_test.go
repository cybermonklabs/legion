package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// previousGraphEdgesMigration is the base's last restatement of graph_edges, which stays
	// unchanged for the release before.
	previousGraphEdgesMigration = "20261125163554_graph_edges_asks_and_tuple_arm_filter"
	// storeClassViewMigration is the migration that creates GraphEdgesView.
	storeClassViewMigration = "20261203125611_graph_edges_store_class"
)

// The ids of the rows writeEveryGraphEdgesArm writes that the tests read back.
const (
	restatedSpec            = "aaaaaaaa-0000-4000-8000-000000000001"
	restatedNotes           = "aaaaaaaa-0000-4000-8000-000000000002"
	restatedBlockAsk        = "bbbbbbbb-0000-4000-8000-000000000001"
	restatedOwnedAsk        = "bbbbbbbb-0000-4000-8000-000000000002"
	restatedPartedAsk       = "bbbbbbbb-0000-4000-8000-000000000003"
	restatedStoredAsk       = "bbbbbbbb-0000-4000-8000-000000000004"
	restatedStoredAnchored  = "cccccccc-0000-4000-8000-000000000006"
	restatedStoredOwned     = "cccccccc-0000-4000-8000-000000000007"
	restatedStoredBlock     = "CORE-1/spec#b2"
	restatedRequirement     = "CORE-1/spec#r1"
	restatedLens            = "eeeeeeee-0000-4000-8000-000000000001"
	restatedTriggeredLens   = "eeeeeeee-0000-4000-8000-000000000002"
	restatedGoneLens        = "eeeeeeee-0000-4000-8000-000000000003"
	restatedFinding         = "lens/" + restatedLens + "#f1"
	restatedRisk            = "ffffffff-0000-4000-8000-000000000001"
	restatedConstraint      = "ffffffff-0000-4000-8000-000000000002"
	restatedRun             = "ffffffff-0000-4000-8000-000000000003"
	restatedAuthor          = "alice@d.example"
	restatedStoredFollower  = "s-stored"
	restatedSession         = "s1"
	restatedNotesFirstBlock = "CORE/notes#b1"
)

// GraphEdgesView (created by 20261203125611_graph_edges_store_class) answers every row
// graph_edges answers, and every row it adds is of the tuple arm's class `store` or comes from
// the `lens_block` arm; at least one row of each holds over writeEveryGraphEdgesArm's fixture.
// Both views' definitions in the catalogue match the SQL in their respective migration files
// (20261203125611 and 20261125163554).
func TestTheStoreClassViewAnswersGraphEdgesAndTheStoreClass(t *testing.T) {
	ctx := context.Background()
	database := openEmptyTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writeEveryGraphEdgesArm(t, tx)
	requireEveryGraphEdgesArmAnswers(t, tx, "graph_edges")
	requireEveryGraphEdgesArmAnswers(t, tx, GraphEdgesView)

	oldRows := graphEdgesInOrder(t, tx, "graph_edges")
	newRows := graphEdgesInOrder(t, tx, GraphEdgesView)
	if missing := rowsMissingFrom(oldRows, newRows); len(missing) > 0 {
		t.Errorf("%s misses %d row(s) that graph_edges answers:\n%q", GraphEdgesView, len(missing), missing)
	}

	oldAnswered := graphEdgesAnswered(t, tx, "graph_edges")
	newAnswered := graphEdgesAnswered(t, tx, GraphEdgesView)

	// Every row in GraphEdgesView that graph_edges does not answer must be of the class `store`
	// or from the `lens_block` arm.
	storePointerKinds := map[string]int{
		"changed_by_run": 0,
		"has_kind":       0,
		"triggered_by":   0,
		"constrained_by": 0,
		"prevented_by":   0,
	}
	storeOwnKinds := map[string]bool{"part_of": true, "authored_by": true}
	storeOwnSources := map[string]int{
		"interaction": 0,
		"lens":        0,
		"risk":        0,
		"constraint":  0,
	}
	lensBlockRows := 0
	for row := range newAnswered {
		if oldAnswered[row] {
			continue
		}
		fromKind, kind := row[0], row[2]
		switch {
		case fromKind == "lens_block" && (storeOwnKinds[kind] || isStorePointerKind(kind)):
			lensBlockRows++
		case isStorePointerKind(kind):
			storePointerKinds[kind]++
		case storeOwnKinds[kind] && isStoreOwnSource(fromKind):
			storeOwnSources[fromKind]++
		default:
			t.Errorf("%s answers %v, which graph_edges does not answer and which is neither class store nor lens_block",
				GraphEdgesView, row)
		}
	}
	for kind, count := range storePointerKinds {
		if count == 0 {
			t.Errorf("%s adds no class-store row of kind %q beyond graph_edges", GraphEdgesView, kind)
		}
	}
	for source, count := range storeOwnSources {
		if count == 0 {
			t.Errorf("%s adds no class-store part_of/authored_by row out of %q beyond graph_edges", GraphEdgesView, source)
		}
	}
	if lensBlockRows == 0 {
		t.Errorf("%s adds no lens_block row beyond graph_edges (the lens_block arm is missing or answered no row)", GraphEdgesView)
	}

	// Verify the fixture's expected rows appear in GraphEdgesView (both the base arms and the
	// store-class and lens_block rows).
	for _, row := range [][5]string{
		// The tuple arm's classes that consult a projection row, each row naming its node.
		{"block", restatedStoredBlock, "part_of", "artifact", "CORE-1/spec"},
		{"block", restatedStoredBlock, "mentions", "issue", "CORE-2"},
		{"block", restatedStoredBlock, "depends_on", "issue", "CORE-1"},
		{"comment", restatedStoredAnchored, "anchored_to", "artifact", "CORE-1/spec"},
		{"comment", restatedStoredOwned, "owned_by", "artifact", "CORE/notes"},
		// An ask's relations, from the tuple arm for the ask whose row names its node and from
		// the asks and ask_followers arms for the asks whose rows name none.
		{"ask", restatedStoredAsk, "anchored_to", "artifact", "CORE/notes"},
		{"ask", restatedStoredAsk, "owned_by", "artifact", "CORE/notes"},
		{"ask", restatedStoredAsk, "followed_by", "session", restatedStoredFollower},
		{"ask", restatedStoredAsk, "shaped", "block", restatedNotesFirstBlock},
		{"ask", restatedBlockAsk, "anchored_to", "artifact", "CORE-1/spec"},
		{"ask", restatedOwnedAsk, "owned_by", "artifact", "CORE/notes"},
		{"ask", restatedPartedAsk, "followed_by", "session", restatedSession},
		// The class `store`.
		{"lens", restatedLens, "changed_by_run", "interaction", restatedRun},
		{"lens", restatedLens, "has_kind", "lens_kind", "pre-mortem"},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens},
		{"block", restatedRequirement, "constrained_by", "constraint", restatedConstraint},
		{"risk", restatedRisk, "prevented_by", "block", "CORE-1/spec#b1"},
		{"lens", restatedLens, "part_of", "issue", "CORE-1"},
		{"lens", restatedLens, "authored_by", "person", restatedAuthor},
		{"risk", restatedRisk, "part_of", "lens", restatedLens},
		{"risk", restatedRisk, "authored_by", "person", restatedAuthor},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-1"},
		{"constraint", restatedConstraint, "authored_by", "person", restatedAuthor},
		{"interaction", restatedRun, "part_of", "issue", "CORE-1"},
		{"interaction", restatedRun, "authored_by", "session", restatedSession},
		// A finding's relations from the lens_block arm.
		{"lens_block", restatedFinding, "part_of", "lens", restatedLens},
		{"lens_block", restatedFinding, "authored_by", "person", restatedAuthor},
		{"lens_block", restatedFinding, "changed_by_run", "interaction", restatedRun},
	} {
		if !newAnswered[row] {
			t.Errorf("%s answers no %v", GraphEdgesView, row)
		}
	}

	// Verify the exact view definitions in the catalogue match the migration files' own text when
	// created under scratch names in this rolled-back transaction.
	requireViewDefinitionMatchesMigration(t, tx, GraphEdgesView, storeClassViewMigration,
		"create view "+GraphEdgesView+" ", "graph_edges_store_class_scratch")
	requireViewDefinitionMatchesMigration(t, tx, "graph_edges", previousGraphEdgesMigration,
		"create or replace view graph_edges ", "graph_edges_previous_scratch")
}

func isStorePointerKind(kind string) bool {
	switch kind {
	case "changed_by_run", "has_kind", "triggered_by", "constrained_by", "prevented_by":
		return true
	default:
		return false
	}
}

func isStoreOwnSource(kind string) bool {
	switch kind {
	case "interaction", "lens", "risk", "constraint":
		return true
	default:
		return false
	}
}

// requireViewDefinitionMatchesMigration compares view's pg_get_viewdef against the definition
// produced by executing migrationStem's SQL under scratchView in tx (which the caller rolls back).
func requireViewDefinitionMatchesMigration(t *testing.T, tx pgx.Tx, view, migrationStem, createPrefix, scratchView string) {
	t.Helper()
	ctx := context.Background()
	var got string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('`+view+`'::regclass, true)`).Scan(&got); err != nil {
		t.Fatalf("read %s's definition: %v", view, err)
	}
	sqlBytes, err := migrationFiles.ReadFile("migrations/" + migrationStem + ".up.sql")
	if err != nil {
		t.Fatalf("read %s: %v", migrationStem, err)
	}
	text := string(sqlBytes)
	if !strings.Contains(text, createPrefix) {
		t.Fatalf("%s does not contain %q", migrationStem, createPrefix)
	}
	scratchSQL := strings.Replace(text, createPrefix, "create view "+scratchView+" ", 1)
	if _, err := tx.Exec(ctx, scratchSQL); err != nil {
		t.Fatalf("create scratch view %s from %s: %v", scratchView, migrationStem, err)
	}
	var want string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('`+scratchView+`'::regclass, true)`).Scan(&want); err != nil {
		t.Fatalf("read scratch view %s's definition: %v", scratchView, err)
	}
	if got != want {
		t.Errorf("%s's definition differs from %s:\ngot:\n%s\nwant:\n%s", view, migrationStem, got, want)
	}
}

// TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation proves that applying every
// migration added by this change over a database migrated with every other migration takes no
// AccessExclusiveLock on any existing table or view that long reads hold, and holds each
// migration's locks above AccessShareLock on existing relations to an exact expected list.
func TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation(t *testing.T) {
	ctx := context.Background()

	type migrationLockSpec struct {
		stem                string
		nonTransactionalOn  string
		wantAboveAccessRead map[string][]string
	}
	specs := []migrationLockSpec{
		{
			stem:                "20261116081010_block_pointer_targets_present",
			wantAboveAccessRead: map[string][]string{},
		},
		{
			stem:               "20261116172615_graph_nodes_proposed_index",
			nonTransactionalOn: "graph_nodes",
			wantAboveAccessRead: map[string][]string{
				"graph_nodes": {"ShareUpdateExclusiveLock"},
			},
		},
		{
			stem:                "20261117042519_block_moved_to_lens",
			wantAboveAccessRead: map[string][]string{},
		},
		{
			stem: "20261122230406_interaction_source",
			wantAboveAccessRead: map[string][]string{
				"graph_nodes":  {"RowExclusiveLock"},
				"graph_tuples": {"RowExclusiveLock"},
			},
		},
		{
			stem:               "20261122230407_graph_nodes_interaction_live_index",
			nonTransactionalOn: "graph_nodes",
			wantAboveAccessRead: map[string][]string{
				"graph_nodes": {"ShareUpdateExclusiveLock"},
			},
		},
		{
			stem: "20261123174710_lens_catalogue",
			wantAboveAccessRead: map[string][]string{
				"graph_nodes":  {"RowExclusiveLock"},
				"graph_tuples": {"RowExclusiveLock"},
			},
		},
		{
			stem: "20261123174720_lens_catalogue_further_kinds",
			wantAboveAccessRead: map[string][]string{
				"graph_nodes":  {"RowExclusiveLock"},
				"graph_tuples": {"RowExclusiveLock"},
			},
		},
		{
			stem:                storeClassViewMigration,
			wantAboveAccessRead: map[string][]string{},
		},
	}

	// Check the literal list against migrations/: every stem exists, is in ascending version
	// order, and matches its non-transactional header.
	stems := make([]string, len(specs))
	var prevVersion string
	for i, spec := range specs {
		stems[i] = spec.stem
		version, _, ok := strings.Cut(spec.stem, "_")
		if !ok {
			t.Fatalf("migration stem %q has no version prefix", spec.stem)
		}
		if prevVersion != "" && version <= prevVersion {
			t.Fatalf("migration %s is not strictly after %s", spec.stem, prevVersion)
		}
		prevVersion = version
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.stem + ".up.sql")
		if err != nil {
			t.Fatalf("migrations/ holds no %s.up.sql: %v", spec.stem, err)
		}
		isNonTx := strings.HasPrefix(string(sqlBytes), "-- pgmigrate:non-transactional\n")
		if isNonTx != (spec.nonTransactionalOn != "") {
			t.Fatalf("%s: non-transactional header is %t, spec nonTransactionalOn is %q",
				spec.stem, isNonTx, spec.nonTransactionalOn)
		}
	}

	// Migrate a fresh database with every migration except this change's own, as a deployed
	// database of the release before meets them as pending.
	db := openEmptyTestStore(t)
	if err := db.migrate(ctx, migrationsWithout(t, stems...)); err != nil {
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
		"graph_nodes":          true,
		"artifacts":            true,
		"comments":             true,
		"messages":             true,
		"message_blocks":       true,
		"asks":                 true,
		"document_blocks":      true,
		"issues":               true,
		"artifact_versions":    true,
		"graph_tuples":         true,
		"document_block_texts": true,
		"ask_block_texts":      true,
		"comment_block_texts":  true,
		"projects":             true,
		"document_search":      true,
		"embeddings":           true,
		"refs":                 true,
		"block_refs":           true,
		"ask_block_refs":       true,
		"comment_block_refs":   true,
		"message_block_refs":   true,
		"comment_blocks":       true,
		"ask_blocks":           true,
		"events":               true,
		"graph_edges":          true,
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

	readRelationLocks := func(pid int32) (map[string][]string, error) {
		rows, err := db.Pool.Query(ctx, `
			select c.relname, l.mode
			from pg_locks l
			join pg_class c on c.oid = l.relation
			where l.pid = $1
			  and l.locktype = 'relation'
			  and l.granted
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
			if !existingRelations[rel] {
				continue
			}
			locks[rel] = append(locks[rel], mode)
		}
		return locks, rows.Err()
	}

	checkLocks := func(stem string, locks map[string][]string, wantAbove map[string][]string) {
		t.Helper()
		aboveRead := map[string][]string{}
		rels := make([]string, 0, len(locks))
		for rel := range locks {
			rels = append(rels, rel)
		}
		slices.Sort(rels)
		for _, rel := range rels {
			for _, mode := range locks[rel] {
				t.Logf("%s lock on existing relation %s: %s", stem, rel, mode)
				if heldRelations[rel] && mode == "AccessExclusiveLock" {
					t.Errorf("%s took AccessExclusiveLock on %s, which long reads hold", stem, rel)
				}
				if mode != "AccessShareLock" {
					aboveRead[rel] = append(aboveRead[rel], mode)
				}
			}
		}
		for rel, modes := range aboveRead {
			want := wantAbove[rel]
			if !slices.Equal(modes, want) {
				t.Errorf("%s locked existing relation %s with %v, want %v", stem, rel, modes, want)
			}
		}
		for rel, want := range wantAbove {
			if got := aboveRead[rel]; !slices.Equal(got, want) {
				t.Errorf("%s locked existing relation %s with %v, want %v", stem, rel, got, want)
			}
		}
	}

	for _, spec := range specs {
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + spec.stem + ".up.sql")
		if err != nil {
			t.Fatalf("read %s: %v", spec.stem, err)
		}

		if spec.nonTransactionalOn == "" {
			tx, err := runnerConn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", spec.stem, err)
			}
			if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("apply %s: %v", spec.stem, err)
			}
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("read pg_locks during %s: %v", spec.stem, err)
			}
			checkLocks(spec.stem, locks, spec.wantAboveAccessRead)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", spec.stem, err)
			}
			continue
		}

		// Non-transactional migration (CREATE INDEX CONCURRENTLY): hold ROW EXCLUSIVE on the
		// index's table on a third connection so the concurrent build waits on that transaction
		// after acquiring its own lock on the table, read pg_locks from db.Pool while it waits,
		// then release the holder and wait for the migration to finish.
		holderConn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect lock holder for %s: %v", spec.stem, err)
		}
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			holderConn.Close(ctx)
			t.Fatalf("begin holder tx for %s: %v", spec.stem, err)
		}
		if _, err := holderTx.Exec(ctx, fmt.Sprintf("lock table %s in row exclusive mode", spec.nonTransactionalOn)); err != nil {
			_ = holderTx.Rollback(ctx)
			holderConn.Close(ctx)
			t.Fatalf("lock %s in row exclusive mode for %s: %v", spec.nonTransactionalOn, spec.stem, err)
		}

		done := make(chan error, 1)
		go func() {
			_, execErr := runnerConn.Exec(ctx, string(sqlBytes))
			done <- execErr
		}()

		var observed map[string][]string
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			locks, err := readRelationLocks(runnerPID)
			if err != nil {
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				<-done
				t.Fatalf("poll pg_locks during %s: %v", spec.stem, err)
			}
			if len(locks) > 0 {
				observed = locks
				break
			}
			select {
			case execErr := <-done:
				_ = holderTx.Rollback(ctx)
				holderConn.Close(ctx)
				t.Fatalf("%s finished before its locks were observed (err=%v)", spec.stem, execErr)
			case <-time.After(10 * time.Millisecond):
			}
		}

		if err := holderTx.Rollback(ctx); err != nil {
			holderConn.Close(ctx)
			<-done
			t.Fatalf("rollback holder tx for %s: %v", spec.stem, err)
		}
		holderConn.Close(ctx)

		if execErr := <-done; execErr != nil {
			t.Fatalf("apply %s: %v", spec.stem, execErr)
		}
		if len(observed) == 0 {
			t.Fatalf("timed out waiting for a granted relation lock from %s", spec.stem)
		}
		checkLocks(spec.stem, observed, spec.wantAboveAccessRead)
	}
}

// migrationsWithout is the embedded set without every file of the migrations it names, each
// named by its file's stem (<version>_<name>). It names at least one: the whole set is
// Store.Migrate's. A name that matches no file fails the test: such a set would be the whole set
// under another name.
func migrationsWithout(t *testing.T, names ...string) fstest.MapFS {
	t.Helper()
	if len(names) == 0 {
		t.Fatal("migrationsWithout names no migration to leave out: migrate the whole set with Store.Migrate")
	}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, name := range names {
		left[name] = true
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		stem, _, _ := strings.Cut(entry.Name(), ".")
		if slices.Contains(names, stem) {
			delete(left, stem)
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	for name := range left {
		t.Fatalf("migrations/ holds no file of %s", name)
	}
	return set
}

// writeEveryGraphEdgesArm writes, in tx, at least one row each arm of graph_edges and
// GraphEdgesView answers, and tuples of every kind the tuple arm and the arm over a finding read:
// the kinds whose class consults a projection row, each row of which names its node, the kinds of
// the class `store`, a finding's relations, newer tuples of a relation that retract it and assert
// it again, and tuples neither view answers - out of a node that is gone, retracted, of a kind no
// class holds, a finding's mention, a mention no block_refs row names, and a value.
func writeEveryGraphEdgesArm(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	made := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	for _, node := range []struct{ kind, id, state string }{
		{"ask", restatedStoredAsk, "live"},
		{"comment", restatedStoredAnchored, "live"},
		{"comment", restatedStoredOwned, "live"},
		{"block", restatedStoredBlock, "live"},
		{"block", restatedRequirement, "live"},
		{"block", restatedFinding, "live"},
		{"lens", restatedLens, "live"},
		{"lens", restatedTriggeredLens, "live"},
		{"lens", restatedGoneLens, "gone"},
		{"risk", restatedRisk, "live"},
		{"constraint", restatedConstraint, "live"},
		{"interaction", restatedRun, "live"},
	} {
		if _, err := tx.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $1, 'project', $3, $4, '{"kind":"user","id":"alice"}', 0)
		`, node.kind, node.id, node.state, made); err != nil {
			t.Fatalf("write the %s node %s: %v", node.kind, node.id, err)
		}
	}

	// The rows the arms over Dispatch's own tables answer, and the rows that name a node of the
	// store, which the tuple arm's classes consult.
	rows := strings.NewReplacer(
		"@spec", restatedSpec,
		"@notes", restatedNotes,
		"@blockAsk", restatedBlockAsk,
		"@ownedAsk", restatedOwnedAsk,
		"@partedAsk", restatedPartedAsk,
		"@storedAsk", restatedStoredAsk,
		"@anchoredComment", "cccccccc-0000-4000-8000-000000000001",
		"@ownedComment", "cccccccc-0000-4000-8000-000000000002",
		"@replyComment", "cccccccc-0000-4000-8000-000000000003",
		"@askReply", "cccccccc-0000-4000-8000-000000000004",
		"@blockReply", "cccccccc-0000-4000-8000-000000000005",
		"@storedAnchored", restatedStoredAnchored,
		"@storedOwned", restatedStoredOwned,
		"@rootMessage", "dddddddd-0000-4000-8000-000000000001",
		"@messageReply", "dddddddd-0000-4000-8000-000000000002",
		"@messageBlockReply", "dddddddd-0000-4000-8000-000000000003",
	).Replace(`
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'Parent', '{"kind":"user","id":"alice"}', 'A');
		insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('CORE-2', 'CORE', 2, 'Child', '{"kind":"user","id":"alice"}', 'B', 'CORE-1');
		insert into issue_links (issue_key, kind, target_key) values ('CORE-2', 'blocked_by', 'CORE-1');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('@spec', 'CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
		insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ('@notes', 'CORE', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}');

		insert into asks (id, issue_key, author, question, block_id, block_artifact_id)
		values ('@blockAsk', 'CORE-1', '{"kind":"user","id":"alice"}', 'block?', 'b1', '@spec');
		insert into asks (id, artifact_id, author, question)
		values ('@ownedAsk', '@notes', '{"kind":"user","id":"alice"}', 'owned?');
		insert into asks (id, issue_key, author, question)
		values ('@partedAsk', 'CORE-1', '{"kind":"user","id":"alice"}', 'parted?');
		insert into ask_followers (ask_id, session_id) values ('@partedAsk', 's1');
		insert into asks (id, artifact_id, author, question, anchor, node_kind, node_address)
		values ('@storedAsk', '@notes', '{"kind":"user","id":"alice"}', 'held?',
		        '{"artifact_id": "@notes"}', 'ask', '@storedAsk');
		insert into ask_followers (ask_id, session_id, node_kind, node_address)
		values ('@storedAsk', 's-stored', 'ask', '@storedAsk');

		insert into comments (id, issue_key, author, body, anchor)
		values ('@anchoredComment', 'CORE-1', '{"kind":"user","id":"alice"}', 'anchored',
		        '{"artifact_id": "@spec", "mark_id": "m1"}');
		insert into comments (id, artifact_id, author, body)
		values ('@ownedComment', '@notes', '{"kind":"user","id":"alice"}', 'owned');
		insert into comments (id, issue_key, author, body, reply_to, answers)
		values ('@replyComment', 'CORE-1', '{"kind":"user","id":"alice"}', 'reply', '@anchoredComment', '@ownedComment');
		insert into comments (id, issue_key, author, body, ask_id, replies_to_block)
		values ('@askReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'about that part', '@partedAsk', 'ask/@partedAsk#b1');
		insert into comments (id, issue_key, author, body, replies_to_block)
		values ('@blockReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'about that paragraph', 'comment/@ownedComment#b1');
		insert into comments (id, issue_key, author, body, anchor, node_kind, node_address)
		values ('@storedAnchored', 'CORE-1', '{"kind":"user","id":"alice"}', 'held anchored',
		        '{"artifact_id": "@spec"}', 'comment', '@storedAnchored');
		insert into comments (id, artifact_id, author, body, node_kind, node_address)
		values ('@storedOwned', '@notes', '{"kind":"user","id":"alice"}', 'held owned', 'comment', '@storedOwned');

		insert into messages (id, issue_key, author, body)
		values ('@rootMessage', 'CORE-1', '{"kind":"session","id":"s1"}', 'hello');
		insert into messages (id, issue_key, author, body, in_reply_to)
		values ('@messageReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'hi', '@rootMessage');
		insert into messages (id, issue_key, author, body, replies_to_block)
		values ('@messageBlockReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'about that paragraph', 'message/@rootMessage#b1');
		insert into refs (from_kind, from_id, to_kind, to_id, source_seq)
		values ('message', '@rootMessage', 'issue', 'CORE-2', 42);

		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'acme/core', 'main', 1, '{"kind":"user","id":"alice"}');
		insert into architecture_snapshots (id, project_key, commit, files) values (900, 'CORE', 'c1', '{}');
		insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ('CORE', 'core', 'Core', '', null, 900, (select id from architecture_sources where project_key = 'CORE'));
		insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		values ('CORE', 'api', 'API', '', 'core', 900, (select id from architecture_sources where project_key = 'CORE'));
		insert into component_depends (project_key, from_id, to_id) values ('CORE', 'api', 'core');
		insert into issue_components (issue_key, mode) values ('CORE-2', 'explicit');
		insert into issue_component_members (issue_key, project_key, component_id) values ('CORE-2', 'CORE', 'api');

		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ('@spec', 'b1', 'CORE-1/spec#b1', 'paragraph', 'x', 'x', 1, now()),
		       ('@notes', 'b1', 'CORE/notes#b1', 'paragraph', 'y', 'y', 1, now());
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at,
		                             node_kind, node_address)
		values ('@spec', 'b2', 'CORE-1/spec#b2', 'paragraph', 'z', 'z', 1, now(), 'block', 'CORE-1/spec#b2');
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq)
		values ('@spec', 'b1', 'CORE-1/spec#b1', 'issue', 'CORE-2', 'mentions', 1, 7);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq,
		                        node_kind, node_address)
		values ('@spec', 'b2', 'CORE-1/spec#b2', 'issue', 'CORE-2', 'mentions', 1, 8, 'block', 'CORE-1/spec#b2'),
		       ('@spec', 'b2', 'CORE-1/spec#b2', 'issue', 'CORE-1', 'depends_on', 1, null, 'block', 'CORE-1/spec#b2'),
		       ('@spec', 'b1', 'CORE-1/spec#b1', 'block', 'CORE/notes#b1', 'shaped', 1, null, 'ask', '@storedAsk');

		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at,
		                            changed_revision, changed_at, removed_at)
		values ('@ownedComment', 'b1', 'comment/@ownedComment#b1', 0, 'paragraph', 'x', 'x', now(), 1, now(), null),
		       ('@ownedComment', 'b2', 'comment/@ownedComment#b2', null, 'paragraph', 'y', 'y', now(), 1, now(), now());
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, source_seq)
		values ('@ownedComment', 'b1', 'comment/@ownedComment#b1', 'issue', 'CORE-2', 9),
		       ('@ownedComment', 'b2', 'comment/@ownedComment#b2', 'issue', 'CORE-1', 10);
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ('@rootMessage', 'b1', 'message/@rootMessage#b1', 0, 'paragraph', 'z', 'z', now(), now());
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, source_seq)
		values ('@rootMessage', 'b1', 'message/@rootMessage#b1', 'issue', 'CORE-2', 11);
		insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_at,
		                        changed_revision, changed_at)
		values ('@partedAsk', 'b1', 'ask/@partedAsk#b1', 0, 'question', 'q', 'q', now(), 1, now());
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, source_seq)
		values ('@partedAsk', 'b1', 'ask/@partedAsk#b1', 'issue', 'CORE-2', 12);
	`)
	if _, err := tx.Exec(ctx, rows); err != nil {
		t.Fatalf("write the rows of the view's arms: %v", err)
	}

	// The tuples, in the order the store appends them: a later tuple of one relation is the newer.
	for index, tuple := range []struct {
		fromKind, fromID, kind, toKind, toID string
		asserted                             bool
		sourceSeq                            int64
	}{
		{"block", restatedStoredBlock, "in_document", "artifact", "CORE-1/spec", true, 0},
		{"block", restatedStoredBlock, "mentions", "issue", "CORE-2", true, 8},
		{"block", restatedStoredBlock, "depends_on", "issue", "CORE-1", true, 0},
		{"comment", restatedStoredAnchored, "anchored_to", "artifact", "CORE-1/spec", true, 0},
		{"comment", restatedStoredOwned, "owned_by", "artifact", "CORE/notes", true, 0},
		{"ask", restatedStoredAsk, "anchored_to", "artifact", "CORE/notes", true, 0},
		{"ask", restatedStoredAsk, "owned_by", "artifact", "CORE/notes", true, 0},
		{"ask", restatedStoredAsk, "followed_by", "session", restatedStoredFollower, true, 0},
		{"ask", restatedStoredAsk, "shaped", "block", restatedNotesFirstBlock, true, 0},

		{"lens", restatedLens, "part_of", "issue", "CORE-1", true, 0},
		{"lens", restatedLens, "authored_by", "person", restatedAuthor, true, 0},
		{"lens", restatedLens, "has_kind", "lens_kind", "pre-mortem", true, 0},
		{"lens", restatedLens, "changed_by_run", "interaction", restatedRun, true, 0},
		{"lens", restatedTriggeredLens, "part_of", "artifact", "CORE-1/spec", true, 0},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, true, 0},
		{"risk", restatedRisk, "part_of", "lens", restatedLens, true, 0},
		{"risk", restatedRisk, "authored_by", "person", restatedAuthor, true, 0},
		{"risk", restatedRisk, "prevented_by", "block", "CORE-1/spec#b1", true, 0},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-1", true, 0},
		{"constraint", restatedConstraint, "authored_by", "person", restatedAuthor, true, 0},
		{"block", restatedRequirement, "constrained_by", "constraint", restatedConstraint, true, 0},
		{"interaction", restatedRun, "part_of", "issue", "CORE-1", true, 0},
		{"interaction", restatedRun, "authored_by", "session", restatedSession, true, 0},

		{"block", restatedFinding, "part_of", "lens", restatedLens, true, 0},
		{"block", restatedFinding, "authored_by", "person", restatedAuthor, true, 0},
		{"block", restatedFinding, "changed_by_run", "interaction", restatedRun, true, 0},

		// A relation retracted and asserted again, answered at its newest tuple.
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, false, 0},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, true, 0},
		// Tuples neither view answers.
		{"lens", restatedGoneLens, "part_of", "issue", "CORE-1", true, 0},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", true, 0},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", false, 0},
		{"comment", restatedStoredAnchored, "authored_by", "person", restatedAuthor, true, 0},
		{"block", restatedStoredBlock, "part_of", "block", "CORE-1/spec#b1", true, 0},
		{"block", restatedStoredBlock, "mentions", "issue", "CORE-1", true, 0},
		{"block", restatedFinding, "mentions", "issue", "CORE-2", true, 0},
		{"lens", restatedLens, "state", "value", "live", true, 0},
	} {
		if _, err := tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0, nullif($7::bigint, 0), $8)
		`, tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID,
			made.Add(time.Duration(index+1)*time.Minute), tuple.sourceSeq, tuple.asserted); err != nil {
			t.Fatalf("write the tuple %s %s %s %s %s: %v", tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, err)
		}
	}
}

// requireEveryGraphEdgesArmAnswers runs each arm of view as the database states it
// (pg_get_viewdef) on its own and fails the test for each that answers no row.
func requireEveryGraphEdgesArmAnswers(t *testing.T, tx pgx.Tx, view string) {
	t.Helper()
	ctx := context.Background()
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('`+view+`'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read %s's definition: %v", view, err)
	}
	for index, arm := range strings.Split(definition, "UNION ALL") {
		arm = strings.TrimSuffix(strings.TrimSpace(arm), ";")
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from (`+arm+`) arm`).Scan(&rows); err != nil {
			t.Fatalf("count arm %d of %s: %v\n%s", index+1, view, err, arm)
		}
		if rows == 0 {
			t.Errorf("arm %d of %s answers no row of the fixture:\n%s", index+1, view, arm)
		}
	}
}

// graphEdgesInOrder is every row of view as text, ordered by every column.
func graphEdgesInOrder(t *testing.T, tx pgx.Tx, view string) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select edge::text from `+view+` edge
		order by edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq`)
	if err != nil {
		t.Fatalf("read %s: %v", view, err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", view, err)
	}
	return edges
}

// graphEdgesAnswered is each (from_kind, from_id, kind, to_kind, to_id) view answers.
func graphEdgesAnswered(t *testing.T, tx pgx.Tx, view string) map[[5]string]bool {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select from_kind, from_id, kind, to_kind, to_id from `+view)
	if err != nil {
		t.Fatalf("read %s: %v", view, err)
	}
	defer rows.Close()
	answered := map[[5]string]bool{}
	for rows.Next() {
		var row [5]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3], &row[4]); err != nil {
			t.Fatalf("read %s: %v", view, err)
		}
		answered[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", view, err)
	}
	return answered
}

// rowsMissingFrom is each row of rows that other does not hold.
func rowsMissingFrom(rows, other []string) []string {
	var missing []string
	for _, row := range rows {
		if !slices.Contains(other, row) {
			missing = append(missing, row)
		}
	}
	return missing
}
