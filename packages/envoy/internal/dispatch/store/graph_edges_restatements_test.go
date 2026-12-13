package store

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The migrations that restate graph_edges after 20261109215947 these tests name: the one that adds
// the tuple arm's class `store` and the arm answering a finding's relations as `lens_block`, the
// one that restated the view last on that line (cybermonklabs/legion#4193), the last of the line
// that moved the inbox's items into the store (cybermonklabs/legion#4182) and the restatements
// before it on that line, and the one that restates the view last, with every change of both
// lines.
const (
	storeClassRestatement     = "20261126050002_graph_edges_asks_and_store_class"
	storeClassLastRestatement = "20261126050007_graph_edges_store_class_last"
	lastRestatement           = "20261126050008_graph_edges_one_inbox_and_store_class"
)

// inboxRestatements are the restatements of graph_edges of the line that moved the inbox's items
// into the store, which a database of the store class's line meets as pending migrations.
var inboxRestatements = []string{
	"20261126045001_graph_edges_message_tuples",
	"20261126045002_graph_edges_comment_tuples",
	"20261126045003_graph_edges_item_block_tuples",
	"20261126045004_graph_edges_identity_mentions",
	"20261126045005_graph_edges_identity_and_tuple_arm_filter",
}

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
	// The rows of the inbox's line's arms: a comment and a message the fixture writes beside the
	// rest, and three items and a comment's block whose rows that line marks stored.
	restatedOwnedComment     = "cccccccc-0000-4000-8000-000000000002"
	restatedRootMessage      = "dddddddd-0000-4000-8000-000000000001"
	restatedHeldBlockReply   = "cccccccc-0000-4000-8000-000000000008"
	restatedHeldAskReply     = "cccccccc-0000-4000-8000-000000000009"
	restatedHeldMessageReply = "dddddddd-0000-4000-8000-000000000004"
	restatedHeldCommentBlock = "comment/" + restatedOwnedComment + "#b3"
)

// The last restatement of graph_edges (20261126050008) answers every row 20261126050002's view
// answered, and no other. The fixture gives every arm of the migrated view at least one row. It
// holds a tuple of each kind of the class `store` (changed_by_run, has_kind, triggered_by,
// constrained_by and prevented_by, and the part_of and authored_by of a lens, a risk, a
// constraint and an interaction), a finding's relations, which the arm after the tuple arm
// answers as `lens_block`, an ask's relations from the asks arms and from the tuple arm, and
// tuples neither view answers. For each arm the line that moved the inbox's items into the store
// added (cybermonklabs/legion#4182) - the identity arm, the three arms of the replies to a block
// and the item block arm - it holds a row of the store whose row in its own table that line's
// writers mark, which 20261126050002's view answers from that table or, for the mention of a
// person, through its block_refs row, dated as the store's tuple is. The test reads the view
// under the migrated definition, then restates it with 20261126050002's own text in a
// transaction it rolls back, and reads it again. The two answers are equal row for row, so a
// database that ran 20261126050002 alone reads the same rows after it runs 20261126050008.
func TestTheLastGraphEdgesRestatementAnswersWhatTheStoreClassRestatementAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	storeClassView, err := migrationFiles.ReadFile("migrations/" + storeClassRestatement + ".up.sql")
	if err != nil {
		t.Fatalf("read %s: %v", storeClassRestatement, err)
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writeEveryGraphEdgesArm(t, tx)
	requireEveryGraphEdgesArmAnswers(t, tx)
	migrated := graphEdgesInOrder(t, tx)

	if _, err := tx.Exec(ctx, string(storeClassView)); err != nil {
		t.Fatalf("restate graph_edges with %s: %v", storeClassRestatement, err)
	}
	restated := graphEdgesInOrder(t, tx)
	answered := graphEdgesAnswered(t, tx)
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
		// A finding's relations.
		{"lens_block", restatedFinding, "part_of", "lens", restatedLens},
		{"lens_block", restatedFinding, "authored_by", "person", restatedAuthor},
		{"lens_block", restatedFinding, "changed_by_run", "interaction", restatedRun},
		// The rows of the inbox's line's arms, each answered here from its own table or, for the
		// mention of a person, from the tuple arm through its block_refs row.
		{"block", restatedStoredBlock, "mentions", "person", restatedAuthor},
		{"message", restatedHeldMessageReply, "replies_to", "message_block", "message/" + restatedRootMessage + "#b1"},
		{"comment", restatedHeldBlockReply, "replies_to", "comment_block", "comment/" + restatedOwnedComment + "#b1"},
		{"comment", restatedHeldAskReply, "replies_to", "ask", restatedPartedAsk},
		{"comment", restatedHeldAskReply, "replies_to", "ask_block", "ask/" + restatedPartedAsk + "#b1"},
		{"comment_block", restatedHeldCommentBlock, "part_of", "comment", restatedOwnedComment},
	} {
		if !answered[row] {
			t.Errorf("%s's graph_edges answers no %v: the fixture holds no row of that kind", storeClassRestatement, row)
		}
	}
	if !slices.Equal(migrated, restated) {
		t.Errorf("graph_edges as migrated answers %d rows and as %s states it %d\nonly as migrated: %q\nonly as %s states it: %q",
			len(migrated), storeClassRestatement, len(restated),
			rowsMissingFrom(migrated, restated), storeClassRestatement, rowsMissingFrom(restated, migrated))
	}
}

// graph_edges ends on 20261126050008's definition whatever else a database ran before it. From
// empty a database runs 20261120122700, 20261125163553 and 20261125163554, then 20261126045001 to
// 20261126045005, then 20261126050002, 20261126050007 and 20261126050008, in version order. A
// database of either line holds every other version, some of them numbered above these
// (20261126203311_delivery_run_jobs_failed), and meets the other line's restatements and
// 20261126050008 as pending migrations, which the runner applies whatever their number, in version
// order: it too runs 20261126050008 after every other restatement. The inbox's line's database
// runs the set without 20261126050002, 20261126050007 and 20261126050008, the store class's line's
// the set without 20261126045001 to 20261126045005 and 20261126050008, and each then the whole
// set; the third runs the whole set from empty. The three views have one definition, and it is
// the one 20261126050008's own text states, restated over the third in a transaction the test
// rolls back.
func TestGraphEdgesEndsOnOneDefinitionWhateverOrderItsRestatementsRan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const fromEmptyName = "from empty"
	databases := map[string]*Store{}
	for name, left := range map[string][]string{
		"the inbox's line first":       {storeClassRestatement, storeClassLastRestatement, lastRestatement},
		"the store class's line first": append(slices.Clone(inboxRestatements), lastRestatement),
	} {
		database := openEmptyTestStore(t)
		if err := database.migrate(ctx, migrationsWithout(t, left...)); err != nil {
			t.Fatalf("migrate without %v: %v", left, err)
		}
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("migrate the rest of the set after %s: %v", name, err)
		}
		databases[name] = database
	}
	fromEmpty := openEmptyTestStore(t)
	if err := fromEmpty.Migrate(ctx); err != nil {
		t.Fatalf("migrate from empty: %v", err)
	}
	databases[fromEmptyName] = fromEmpty
	definitions := map[string]string{}
	for name, database := range databases {
		var definition string
		if err := database.Pool.QueryRow(ctx, `select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
			t.Fatalf("read graph_edges' definition %s: %v", name, err)
		}
		definitions[name] = definition
	}
	for name, definition := range definitions {
		if definition != definitions[fromEmptyName] {
			t.Errorf("graph_edges' definition differs by the order its restatements ran in\n%s:\n%s\n%s:\n%s",
				name, definition, fromEmptyName, definitions[fromEmptyName])
		}
	}

	lastView, err := migrationFiles.ReadFile("migrations/" + lastRestatement + ".up.sql")
	if err != nil {
		t.Fatalf("read %s: %v", lastRestatement, err)
	}
	tx, err := fromEmpty.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, string(lastView)); err != nil {
		t.Fatalf("restate graph_edges with %s: %v", lastRestatement, err)
	}
	var restated string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('graph_edges', true)`).Scan(&restated); err != nil {
		t.Fatalf("read graph_edges' definition as %s states it: %v", lastRestatement, err)
	}
	if restated != definitions["from empty"] {
		t.Errorf("graph_edges ends on a definition other than %s's\nfrom empty:\n%s\nas %s states it:\n%s",
			lastRestatement, definitions["from empty"], lastRestatement, restated)
	}
}

// A stopped upgrade leaves its last committed view serving the previous build. Starting from
// the base's own migration bytes keeps the inbox's side tables and markers out of the fixture.
func TestEveryCommittedInboxMigrationPreservesTheBaseGraphEdges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const baseVersion = 20261126050007
	const throughVersion = 20261126050008
	migrations := shippedMigrations(t)
	older := readOneInboxOlderMigrations(t)
	base := fstest.MapFS{}
	for _, migration := range migrations {
		if migration.Version > baseVersion {
			continue
		}
		if _, ok := older[migration.Name]; !ok {
			continue
		}
		if !migrationMatchesOlder(migration, older) {
			t.Fatalf("the base fixture needs %s's original bytes from %s", migration.Name, olderMigrationsPath)
		}
		base["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
	}
	for _, stem := range []string{storeClassRestatement, storeClassLastRestatement} {
		if _, ok := base["migrations/"+stem+".up.sql"]; !ok {
			t.Fatalf("the base fixture holds no %s", stem)
		}
	}
	admin := adminDatabaseURL(t)
	ladder := ladderOver(t, admin, base)
	template := ladder.template(t, admin, latestVersion)
	name := "dispatch_test_" + randomDatabaseSuffix(t)
	database := openDatabaseCopy(t, admin, name, template)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's graph write: %v", err)
	}
	defer tx.Rollback(ctx)
	writeBaseGraphEdgesUpgradeFixture(t, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's graph write: %v", err)
	}
	reader, err := pgx.Connect(ctx, databaseOn(admin, name))
	if err != nil {
		t.Fatalf("open the previous build's reader: %v", err)
	}
	defer reader.Close(ctx)
	if !t.Run("base", func(t *testing.T) { requireBaseGraphEdgesUpgradeAnswers(t, reader) }) {
		return
	}
	recorded := recordedVersions(t, database)
	for _, migration := range migrations {
		if migration.Version > throughVersion {
			break
		}
		if slices.Contains(recorded, migration.Version) {
			continue
		}
		if err := database.MigrateThrough(ctx, migration.Version); err != nil {
			t.Fatalf("upgrade through %s: %v", migration.Name, err)
		}
		t.Run(migration.Name, func(t *testing.T) {
			var committed bool
			if err := reader.QueryRow(ctx, `select exists (
				select 1 from schema_migrations where version = $1::bigint
			)`, migration.Version).Scan(&committed); err != nil {
				t.Fatalf("read the committed boundary: %v", err)
			}
			if !committed {
				t.Fatal("the previous build's reader cannot see the migration's version")
			}
			requireBaseGraphEdgesUpgradeAnswers(t, reader)
		})
	}
}

func writeBaseGraphEdgesUpgradeFixture(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	made := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	for _, node := range []struct{ kind, id, state string }{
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
			t.Fatalf("write the base's %s node %s: %v", node.kind, node.id, err)
		}
	}
	rows := strings.NewReplacer(
		"@spec", restatedSpec,
		"@requirement", restatedRequirement,
	).Replace(`
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'Parent', '{"kind":"user","id":"alice"}', 'A'),
		       ('CORE-2', 'CORE', 2, 'Referenced', '{"kind":"user","id":"alice"}', 'B');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('@spec', 'CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt,
		                             changed_version, changed_at, node_kind, node_address)
		values ('@spec', 'r1', '@requirement', 'paragraph', 'x', 'Requirement', 1, now(), 'block', '@requirement');
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version,
		                        source_seq, node_kind, node_address)
		values ('@spec', 'r1', '@requirement', 'issue', 'CORE-2', 'mentions', 1, 8, 'block', '@requirement');
	`)
	if _, err := tx.Exec(ctx, rows); err != nil {
		t.Fatalf("write the base's reference rows: %v", err)
	}
	for index, tuple := range []struct {
		fromKind, fromID, kind, toKind, toID string
		asserted                             bool
	}{
		{"block", restatedRequirement, "in_document", "artifact", "CORE-1/spec", true},
		{"block", restatedRequirement, "mentions", "issue", "CORE-2", true},
		{"block", restatedRequirement, "constrained_by", "constraint", restatedConstraint, true},
		{"lens", restatedLens, "part_of", "issue", "CORE-1", true},
		{"lens", restatedLens, "authored_by", "person", restatedAuthor, true},
		{"lens", restatedLens, "has_kind", "lens_kind", "pre-mortem", true},
		{"lens", restatedLens, "changed_by_run", "interaction", restatedRun, true},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, true},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, false},
		{"lens", restatedTriggeredLens, "triggered_by", "lens", restatedLens, true},
		{"risk", restatedRisk, "part_of", "lens", restatedLens, true},
		{"risk", restatedRisk, "prevented_by", "block", "CORE-1/spec#r1", true},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-1", true},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", true},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", false},
		{"interaction", restatedRun, "part_of", "issue", "CORE-1", true},
		{"interaction", restatedRun, "authored_by", "session", restatedSession, true},
		{"block", restatedFinding, "part_of", "lens", restatedLens, true},
		{"block", restatedFinding, "authored_by", "person", restatedAuthor, true},
		{"block", restatedFinding, "changed_by_run", "interaction", restatedRun, true},
		{"lens", restatedGoneLens, "part_of", "issue", "CORE-1", true},
		{"block", restatedRequirement, "mentions", "issue", "CORE-1", true},
		{"block", restatedFinding, "mentions", "issue", "CORE-2", true},
		{"lens", restatedLens, "state", "value", "live", true},
	} {
		if _, err := tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted, legacy_source_seq)
			values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0, $7,
			        case when $1::text = 'block' and $2::text = $8 and $3::text = 'mentions'
			                  and $4::text = 'issue' and $5::text = 'CORE-2' then 8 end)
		`, tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID,
			made.Add(time.Duration(index+1)*time.Minute), tuple.asserted, restatedRequirement); err != nil {
			t.Fatalf("write the base's tuple %v: %v", tuple, err)
		}
	}
}

func requireBaseGraphEdgesUpgradeAnswers(t *testing.T, reader Queryer) {
	t.Helper()
	for _, reading := range []struct {
		name, predicate string
		id              any
		want            []string
	}{
		{"graph", "from_id = $1", restatedRequirement, []string{
			"block " + restatedRequirement + " constrained_by constraint " + restatedConstraint,
			"block " + restatedRequirement + " mentions issue CORE-2",
			"block " + restatedRequirement + " part_of artifact CORE-1/spec",
		}},
		{"references", "to_kind = 'interaction' and to_id = $1", restatedRun, []string{
			"lens " + restatedLens + " changed_by_run interaction " + restatedRun,
			"lens_block " + restatedFinding + " changed_by_run interaction " + restatedRun,
		}},
		{"lens", "from_kind = 'lens' and from_id = $1", restatedLens, []string{
			"lens " + restatedLens + " authored_by person " + restatedAuthor,
			"lens " + restatedLens + " changed_by_run interaction " + restatedRun,
			"lens " + restatedLens + " has_kind lens_kind pre-mortem",
			"lens " + restatedLens + " part_of issue CORE-1",
		}},
		{"finding", "from_id = $1", restatedFinding, []string{
			"lens_block " + restatedFinding + " authored_by person " + restatedAuthor,
			"lens_block " + restatedFinding + " changed_by_run interaction " + restatedRun,
			"lens_block " + restatedFinding + " part_of lens " + restatedLens,
		}},
		{"unprojected relations", "from_id = any($1::text[])", []string{restatedRisk, restatedConstraint, restatedRun, restatedTriggeredLens, restatedGoneLens}, []string{
			"constraint " + restatedConstraint + " part_of issue CORE-1",
			"interaction " + restatedRun + " authored_by session " + restatedSession,
			"interaction " + restatedRun + " part_of issue CORE-1",
			"lens " + restatedTriggeredLens + " triggered_by lens " + restatedLens,
			"risk " + restatedRisk + " part_of lens " + restatedLens,
			"risk " + restatedRisk + " prevented_by block CORE-1/spec#r1",
		}},
	} {
		rows, err := reader.Query(context.Background(), `
			select concat_ws(' ', from_kind, from_id, kind, to_kind, to_id)
			from graph_edges where `+reading.predicate, reading.id)
		if err != nil {
			t.Fatalf("%s: read the base's graph: %v", reading.name, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: read the base's graph: %v", reading.name, err)
		}
		slices.Sort(got)
		slices.Sort(reading.want)
		if !slices.Equal(got, reading.want) {
			t.Errorf("%s answers %q, want the base's %q", reading.name, got, reading.want)
		}
	}
}

// A completed upgrade keeps its graph and recorded identities when a later build accepts an
// earlier file of a restatement; accepting that file must not replay it or rewrite its record.
func TestGraphRestatementsKeepPreviouslyRecordedFilesBootable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the completed upgrade's graph write: %v", err)
	}
	defer tx.Rollback(ctx)
	writeEveryGraphEdgesArm(t, tx)
	want := graphEdgesInOrder(t, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the completed upgrade's graph: %v", err)
	}
	for _, recorded := range []struct{ name, checksum string }{
		{"20261126045001_graph_edges_message_tuples.up.sql", "059be320838c8988899f71d6c4416d5dd5fe79383cf1ff91ef126e3a8e053a2f"},
		{"20261126045001_graph_edges_message_tuples.up.sql", "98b1e50b0fca1b20d3d8ef62e5d5abd2e9dca49b4d41dae43a5fa7f4b75e4bc4"},
		{"20261126045002_graph_edges_comment_tuples.up.sql", "a4da19cc2ae8e83ca1513c8015fc5a4ba7abc9c3a042a972ce6162f8f8a00853"},
		{"20261126045002_graph_edges_comment_tuples.up.sql", "1abbeb9e9cbbfe187b62e0d4e65cfdb649e82f1a28da7209cfbe3b68aad38625"},
		{"20261126045003_graph_edges_item_block_tuples.up.sql", "fd9a3863c726044da2b380fab8ebeea72f9c1c33b2a51e2322398b4b2a11ad68"},
		{"20261126045003_graph_edges_item_block_tuples.up.sql", "cad72a9ac55dfdf2359bb14080567f3f1e5584d7281a998454ed87ba82f1cfeb"},
		{"20261126045004_graph_edges_identity_mentions.up.sql", "e821f48e9ed9f67b10f54b0abb91f44f89b6224fc3c5b3942c77ee3612f1cb7c"},
		{"20261126045004_graph_edges_identity_mentions.up.sql", "b5c10b50160b086f75ab96dbae45c5d9b56f5f65187c91a06d6be635968196d5"},
		{"20261126045005_graph_edges_identity_and_tuple_arm_filter.up.sql", "b0c724deae7879ead971f8f78bcd115e6dd123364ffe33774acf65745f2487c1"},
		{"20261126045005_graph_edges_20261126045005.up.sql", "aba45ad589bfc24fd630815ef4fa4d67630e2342a730e5650fbb88daae76d97e"},
		{"20261126045005_graph_edges_20261126045005.up.sql", "9f963f822d1b127e61de4d80dc133c9632139a0cf2369282584c48721af10f01"},
		{"20261126045005_graph_edges_20261126045005.up.sql", "c198742d5f77f6b6cbefb157aee416d339351d6bf60fe5698830429560b0b704"},
		{"20261126045005_graph_edges_20261126045005.up.sql", "3ff5c88f12d344f3d53d51135561c3d9f6a91e3299654ebf92e1b7cdc02aea0a"},
		{"20261126045005_graph_edges_20261126045005.up.sql", "f4265652a07e0d5f544de47e63edd5581c6451916c643782f89f2c00f48b5658"},
		{"20261126045005_graph_edges_identity_and_tuple_arm_filter.up.sql", "8282c01c8573fb92e86236f762f7a0625de76eb2839396d80cb1cd8432f61324"},
		{"20261126050008_graph_edges_one_inbox_and_store_class.up.sql", "8c488b6e9341451d473196be2e8834ba13104094482aa61db2b6b08eeb6e5366"},
		{"20261126050008_graph_edges_one_inbox_and_store_class.up.sql", "d03a852d0893cbd5603eabd0eb2343b763a2ca41a378b5dd0a1e3423afaa9f0d"},
		{"20261126050008_graph_edges_one_inbox_and_store_class.up.sql", "92ffab826550ba091459909e5e2ed2353bfa7a6e7e5b3e8b95a0a914d7cd3ba8"},
		{"20261126050008_graph_edges_one_inbox_and_store_class.up.sql", "90413c554986e77f05b1031a34057194a516cf6598c6c0c4c200e7067824ce61"},
	} {
		t.Run(recorded.name+"/"+recorded.checksum[:12], func(t *testing.T) {
			version := oooVersion(t, recorded.name)
			if _, err := database.Pool.Exec(ctx, `
				update schema_migrations set name = $2, checksum = $3, applied_checksum = $3
				where version = $1::bigint
			`, version, recorded.name, recorded.checksum); err != nil {
				t.Fatalf("restore the earlier build's migration record: %v", err)
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("boot over the previously recorded file: %v", err)
			}
			var name, checksum, applied string
			if err := database.Pool.QueryRow(ctx, `
				select name, checksum, applied_checksum from schema_migrations where version = $1::bigint
			`, version).Scan(&name, &checksum, &applied); err != nil {
				t.Fatalf("read the earlier build's migration record: %v", err)
			}
			if name != recorded.name || checksum != recorded.checksum || applied != recorded.checksum {
				t.Errorf("boot rewrote the earlier build's record to (%q, %q, %q)", name, checksum, applied)
			}
			read, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the upgraded graph read: %v", err)
			}
			defer read.Rollback(ctx)
			if got := graphEdgesInOrder(t, read); !slices.Equal(got, want) {
				t.Errorf("boot changed the completed upgrade's graph\nmissing: %q\nextra: %q",
					rowsMissingFrom(want, got), rowsMissingFrom(got, want))
			}
		})
	}
	if _, err := database.Pool.Exec(ctx, `
		update schema_migrations set applied_checksum = repeat('0', 64) where version = 20261126050008
	`); err != nil {
		t.Fatalf("record an unrecognized applied text: %v", err)
	}
	if err := database.Migrate(ctx); !pgmigrate.IsRefusal(err) {
		t.Fatalf("boot over an unrecognized applied text = %v, want a migration refusal", err)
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

// writeEveryGraphEdgesArm writes, in tx, at least one row each arm of graph_edges answers, and
// tuples of every kind the tuple arm and the arm over a finding read: the kinds whose class
// consults a projection row, each row of which names its node, the kinds of the class `store`,
// a finding's relations, the rows of the inbox's line's arms with the marks and tuples of the
// store that line's writers write beside them, newer tuples of a relation that retract it and
// assert it again, and
// tuples neither view answers - out of a node that is gone, retracted, of a kind no class holds,
// a finding's mention, a mention no block_refs row names, and a value.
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
		{"message", restatedHeldMessageReply, "live"},
		{"comment", restatedHeldBlockReply, "live"},
		{"comment", restatedHeldAskReply, "live"},
		{"block", restatedHeldCommentBlock, "live"},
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
		"@ownedComment", restatedOwnedComment,
		"@replyComment", "cccccccc-0000-4000-8000-000000000003",
		"@askReply", "cccccccc-0000-4000-8000-000000000004",
		"@blockReply", "cccccccc-0000-4000-8000-000000000005",
		"@storedAnchored", restatedStoredAnchored,
		"@storedOwned", restatedStoredOwned,
		"@rootMessage", restatedRootMessage,
		"@messageReply", "dddddddd-0000-4000-8000-000000000002",
		"@messageBlockReply", "dddddddd-0000-4000-8000-000000000003",
		"@heldBlockReply", restatedHeldBlockReply,
		"@heldAskReply", restatedHeldAskReply,
		"@heldMessageReply", restatedHeldMessageReply,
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

		-- The rows of the arms of the inbox line, each marked as the writers of that line mark it,
		-- its created_at the instant its tuple is stated at: a mention of a person out of a block,
		-- which block_refs holds of the node; a message, a comment and a comment on an ask whose
		-- replies name a block, each naming its node; and a block of a comment naming its node.
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq,
		                        node_kind, node_address)
		values ('@spec', 'b2', 'CORE-1/spec#b2', 'person', 'alice@d.example', 'mentions', 1, null, 'block', 'CORE-1/spec#b2');
		insert into messages (id, issue_key, author, body, replies_to_block, created_at)
		values ('@heldMessageReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'held about that paragraph',
		        'message/@rootMessage#b1', '2026-11-20 09:00:00+00');
		insert into message_nodes (message_id, node_kind, node_address)
		values ('@heldMessageReply', 'message', '@heldMessageReply');
		insert into comments (id, issue_key, author, body, replies_to_block, node_kind, node_address, created_at)
		values ('@heldBlockReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'held about that paragraph',
		        'comment/@ownedComment#b1', 'comment', '@heldBlockReply', '2026-11-20 09:00:00+00');
		insert into comments (id, issue_key, author, body, ask_id, replies_to_block, node_kind, node_address, created_at)
		values ('@heldAskReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'held about that part', '@partedAsk',
		        'ask/@partedAsk#b1', 'comment', '@heldAskReply', '2026-11-20 09:00:00+00');
		insert into comment_tuples_stored (comment_id, tuples_stored)
		values ('@heldBlockReply', true), ('@heldAskReply', true);
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
		                            changed_revision, changed_at, removed_at)
		values ('@ownedComment', 'b3', 'comment/@ownedComment#b3', 1, 'paragraph', 'w', 'w', '2026-11-20 09:00:00+00', now(),
		        1, now(), null);
		insert into comment_block_nodes (comment_id, block_id, node_kind, node_address)
		values ('@ownedComment', 'b3', 'block', 'comment/@ownedComment#b3');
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

		// A mention of a person, which the identity arm answers where 20261126050002's tuple arm
		// answers it through its block_refs row.
		{"block", restatedStoredBlock, "mentions", "person", restatedAuthor, true, 0},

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
	// The tuples of the inbox's line's marked rows, each stated at its row's created_at, so the
	// arm of that line that answers it and the old arm that answers its row date it alike.
	held := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for _, tuple := range [][5]string{
		{"message", restatedHeldMessageReply, "replies_to", "block", "message/" + restatedRootMessage + "#b1"},
		{"comment", restatedHeldBlockReply, "replies_to", "block", "comment/" + restatedOwnedComment + "#b1"},
		{"comment", restatedHeldAskReply, "replies_to", "ask", restatedPartedAsk},
		{"comment", restatedHeldAskReply, "replies_to", "block", "ask/" + restatedPartedAsk + "#b1"},
		{"block", restatedHeldCommentBlock, "part_of", "comment", restatedOwnedComment},
	} {
		if _, err := tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0, null, true)
		`, tuple[0], tuple[1], tuple[2], tuple[3], tuple[4], held); err != nil {
			t.Fatalf("write the tuple %v: %v", tuple, err)
		}
	}
}

// requireEveryGraphEdgesArmAnswers runs each arm of graph_edges as the database states it
// (pg_get_viewdef) on its own and fails the test for each that answers no row.
func requireEveryGraphEdgesArmAnswers(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	var definition string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('graph_edges', true)`).Scan(&definition); err != nil {
		t.Fatalf("read graph_edges' definition: %v", err)
	}
	for index, arm := range strings.Split(definition, "UNION ALL") {
		arm = strings.TrimSuffix(strings.TrimSpace(arm), ";")
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from (`+arm+`) arm`).Scan(&rows); err != nil {
			t.Fatalf("count arm %d of graph_edges: %v\n%s", index+1, err, arm)
		}
		if rows == 0 {
			t.Errorf("arm %d of graph_edges answers no row of the fixture:\n%s", index+1, arm)
		}
	}
}

// graphEdgesInOrder is every row of graph_edges as text, ordered by every column.
func graphEdgesInOrder(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select edge::text from graph_edges edge
		order by edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq`)
	if err != nil {
		t.Fatalf("read graph_edges: %v", err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read graph_edges: %v", err)
	}
	return edges
}

// graphEdgesAnswered is each (from_kind, from_id, kind, to_kind, to_id) graph_edges answers.
func graphEdgesAnswered(t *testing.T, tx pgx.Tx) map[[5]string]bool {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select from_kind, from_id, kind, to_kind, to_id from graph_edges`)
	if err != nil {
		t.Fatalf("read graph_edges: %v", err)
	}
	defer rows.Close()
	answered := map[[5]string]bool{}
	for rows.Next() {
		var row [5]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3], &row[4]); err != nil {
			t.Fatalf("read graph_edges: %v", err)
		}
		answered[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read graph_edges: %v", err)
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
