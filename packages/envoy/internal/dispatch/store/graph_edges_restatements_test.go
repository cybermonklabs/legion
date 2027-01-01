package store

import (
	"context"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Four of the migrations that restate graph_edges after 20261109215947: the one that adds the
// tuple arm's class `store` and the arm answering a finding's relations as `lens_block`, the one
// that restates the view with every change of the restatements before it, the one that restates
// that view with its tuple arm's block_ref probe read by the tuple's source alone, and the one
// that restates that definition with dependency_kind as an eighth column.
const (
	beforeStoreClass          = "20261125163554_graph_edges_asks_and_tuple_arm_filter"
	storeClassRestatement     = "20261126050002_graph_edges_asks_and_store_class"
	storeClassLastRestatement = "20261126050007_graph_edges_store_class_last"
	probeRestatement          = "20261218043224_graph_edges_block_ref_probe_by_source"
	kindsRestatement          = "20261222162113_component_depends_kind"
)

// graphEdgesFromFacts is the migration after which the documents of a comment and of an ask and the
// followers of an ask come from the tuples alone.
const graphEdgesFromFacts = 20270101000300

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
	restatedGoneBlock       = "CORE-1/spec#b3"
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

func TestGraphEdgesMatchOnFreshAndUpgradedStores(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	upgraded := openTestStore(t)
	takeGraphBeforeStoreClass(t, upgraded)
	fresh := openTestStore(t)
	const readKind = "select kind from component_depends limit 0"
	reader := readerTx(t, upgraded)
	role := readerProbeRole(t, reader)
	if err := readAs(t, reader, role, readKind); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("before the graph upgrade, %s as a member of dispatch_reader: %v, want undefined column", readKind, err)
	}
	if err := reader.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Migrate(ctx); err != nil {
		t.Fatalf("apply the outstanding graph restatements: %v", err)
	}
	reader = readerTx(t, upgraded)
	role = readerProbeRole(t, reader)
	for _, query := range []string{readKind, "select dependency_kind from graph_edges limit 0"} {
		if err := readAs(t, reader, role, query); err != nil {
			t.Errorf("after the graph upgrade, %s as a member of dispatch_reader: %v", query, err)
		}
	}
	if err := reader.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	answers := func(database *Store) []graphEdgeAnswer {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		writeEveryGraphEdgesArm(t, tx)
		stateTheFactsOfEveryRow(t, tx)
		edges := graphEdgeAnswers(t, tx)
		requireGraphEdgeRelationships(t, edges)
		return edges
	}
	freshEdges, afterUpgrade := answers(fresh), answers(upgraded)
	if len(freshEdges) != len(afterUpgrade) {
		t.Fatalf("graph_edges returned %d rows on a fresh store and %d after upgrade", len(freshEdges), len(afterUpgrade))
	}
	for i, got := range afterUpgrade {
		if got != freshEdges[i] {
			t.Fatalf("edge %d after upgrade = %v; want %v from a fresh store", i, got, freshEdges[i])
		}
	}
}

// The view as migrated takes a block's membership of its document from the block's document_blocks row, and the
// view as the probe restatement states it from the block's in_document tuple. Both answer the same rows, and
// neither answers a block that is gone while its row stands. Without the tuple the migrated view answers what it
// answered, and the view before it loses the block's part_of, which is the control.
func TestTheKindsRestatementAnswersWhatTheProbeRestatementAnswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, migrationBefore(t, graphEdgesFromFacts))
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writeEveryGraphEdgesArm(t, tx)
	requireEveryGraphEdgesArmAnswers(t, tx)
	if graphEdgesAnswered(t, tx)[[5]string{"block", restatedGoneBlock, "part_of", "artifact", "CORE-1/spec"}] {
		t.Errorf("graph_edges as migrated answers the part_of of %s, which is gone", restatedGoneBlock)
	}
	withoutMemberships := func() []string {
		t.Helper()
		shorter, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the read without memberships: %v", err)
		}
		defer shorter.Rollback(ctx)
		if tag, err := shorter.Exec(ctx, `delete from graph_tuples where kind = 'in_document'`); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("take the in_document tuples away: %d rows, %v", tag.RowsAffected(), err)
		}
		return graphEdgesInOrder(t, shorter)
	}
	migrated := graphEdgesInOrder(t, tx)
	if without := withoutMemberships(); !slices.Equal(migrated, without) {
		t.Errorf("graph_edges as migrated answers other rows without the in_document tuples\nonly with them: %q\nonly without them: %q",
			rowsMissingFrom(migrated, without), rowsMissingFrom(without, migrated))
	}
	if _, err := tx.Exec(ctx, readMigrationText(t, kindsRestatement+".down.sql")); err != nil {
		t.Fatalf("run %s's rollback: %v", kindsRestatement, err)
	}
	probe := graphEdgesInOrder(t, tx)
	if !slices.Equal(migrated, probe) {
		t.Errorf("graph_edges as migrated answers %d rows and as %s states it %d\nonly as migrated: %q\nonly as %s states it: %q",
			len(migrated), probeRestatement, len(probe),
			rowsMissingFrom(migrated, probe), probeRestatement, rowsMissingFrom(probe, migrated))
	}
	if lost := rowsMissingFrom(probe, withoutMemberships()); len(lost) != 1 || !strings.Contains(lost[0], restatedStoredBlock) {
		t.Errorf("the control, graph_edges as %s states it, loses %q without the in_document tuples, want the part_of of %s alone",
			probeRestatement, lost, restatedStoredBlock)
	}
}

func TestTheViewFromTheFactsAnswersWhatTheViewBeforeItAnswered(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, graphEdgesFromFacts))
	text, _ := migrationText(t, database, graphEdgesFromFacts)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	writeEveryGraphEdgesArm(t, tx)
	stateTheFactsOfEveryRow(t, tx)
	read := func() (edges []string, rights string, kinds map[string]int) {
		t.Helper()
		answers := graphEdgeAnswers(t, tx)
		requireGraphEdgeRelationships(t, answers)
		kinds = map[string]int{}
		for _, edge := range answers {
			edges = append(edges, strings.Join(edge.identity[:], " ")+" "+edge.provenance)
			kinds[edge.identity[0]+" "+edge.identity[2]+" "+edge.identity[3]]++
		}
		if err := tx.QueryRow(t.Context(), `
			select concat_ws(' ', relowner::regrole, relacl, reloptions) from pg_class where oid = 'public.graph_edges'::regclass`).Scan(&rights); err != nil {
			t.Fatal(err)
		}
		return edges, rights, kinds
	}
	before, rightsBefore, kinds := read()
	if _, err := tx.Exec(t.Context(), text); err != nil {
		t.Fatalf("replace the view: %v", err)
	}
	after, rightsAfter, _ := read()
	if !slices.Equal(before, after) {
		t.Errorf("the view answered %d edges and answers %d\nonly before: %q\nonly after: %q",
			len(before), len(after), rowsMissingFrom(before, after), rowsMissingFrom(after, before))
	}
	if rightsAfter != rightsBefore {
		t.Errorf("the owner, the rights and the options of the view are\n%s\nwant\n%s", rightsAfter, rightsBefore)
	}
	requireEveryGraphEdgesArmAnswers(t, tx)
	t.Logf("%d edges compared, by kind: %v", len(before), kinds)
}

// stateTheFactsOfEveryRow gives each comment, each ask and each follower that names no node its node
// and its facts, as 20270101000200 finds them in a database that it accepts.
func stateTheFactsOfEveryRow(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select item.kind, item.id::text, item.kind, 'project', 'live', item.created_at, item.author, 0
		from (select 'comment' as kind, id, created_at, author from comments where node_kind is null
			union all select 'ask', id, created_at, author from asks where node_kind is null) item;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select item.kind, item.id::text, stated.relation, 'artifact', document.ref_key, item.created_at, item.author, 0
		from (select 'comment' as kind, id, created_at, author, (anchor ->> 'artifact_id')::uuid as quoted, artifact_id from comments where node_kind is null
			union all select 'ask', id, created_at, author, coalesce(block_artifact_id, (anchor ->> 'artifact_id')::uuid), artifact_id
			from asks where node_kind is null) item
		cross join lateral (values ('anchored_to', item.quoted), ('owned_by', item.artifact_id)) stated (relation, document)
		join artifacts document on document.id = stated.document;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, '{}', 0 from ask_followers where node_kind is null;
		update comments set node_kind = 'comment', node_address = id::text where node_kind is null;
		update asks set node_kind = 'ask', node_address = id::text where node_kind is null;
		update ask_followers set node_kind = 'ask', node_address = ask_id::text where node_kind is null`); err != nil {
		t.Fatalf("state the facts of the rows that name no node: %v", err)
	}
}

func requireGraphEdgeRelationships(t *testing.T, edges []graphEdgeAnswer) {
	t.Helper()
	for _, row := range [][5]string{
		// The arm over the document_blocks rows that name their node.
		{"block", restatedStoredBlock, "part_of", "artifact", "CORE-1/spec"},
		// The tuple arm's classes that consult a projection row, each row naming its node.
		{"block", restatedStoredBlock, "mentions", "issue", "CORE-2"},
		{"block", restatedStoredBlock, "depends_on", "issue", "CORE-1"},
		{"comment", restatedStoredAnchored, "anchored_to", "artifact", "CORE-1/spec"},
		{"comment", restatedStoredOwned, "owned_by", "artifact", "CORE/notes"},
		// An ask's relations.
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
		{"lens_block", restatedFinding, "part_of", "lens", restatedLens},
		{"lens_block", restatedFinding, "authored_by", "person", restatedAuthor},
		{"lens_block", restatedFinding, "changed_by_run", "interaction", restatedRun},
	} {
		if !slices.ContainsFunc(edges, func(edge graphEdgeAnswer) bool { return edge.identity == row }) {
			t.Errorf("graph_edges does not return %v", row)
		}
	}
}

type graphEdgeAnswer struct {
	identity   [5]string
	provenance string
}

func graphEdgeAnswers(t *testing.T, tx pgx.Tx) []graphEdgeAnswer {
	t.Helper()
	rows, err := tx.Query(t.Context(), `
		select from_kind, from_id, kind, to_kind, to_id,
			row(case when created_at = now() then 'fixture transaction start'
			         else created_at::text end, source_seq, dependency_kind)::text
		from graph_edges
		order by 1, 2, 3, 4, 5, 6
	`)
	if err != nil {
		t.Fatal(err)
	}
	edges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphEdgeAnswer, error) {
		var edge graphEdgeAnswer
		id := &edge.identity
		err := row.Scan(&id[0], &id[1], &id[2], &id[3], &id[4], &edge.provenance)
		return edge, err
	})
	if err != nil {
		t.Fatalf("read graph edge answers: %v", err)
	}
	return edges
}

// takeGraphBeforeStoreClass leaves the four restatements pending on a store that ran them: it runs
// their rollbacks and the definition before the first of them, which has none. The two migrations
// that grant the view and set its security are pending too, since the rollback drops the view.
func takeGraphBeforeStoreClass(t *testing.T, database *Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, file := range []string{kindsRestatement + ".down.sql", probeRestatement + ".down.sql", beforeStoreClass + ".up.sql"} {
		if _, err := tx.Exec(ctx, readMigrationText(t, file)); err != nil {
			t.Fatalf("run %s: %v", file, err)
		}
	}
	pending := []string{storeClassRestatement, storeClassLastRestatement, probeRestatement, kindsRestatement,
		strconv.Itoa(readerGrantVersion), "20261225163002_graph_edges_security_invoker"}
	deleted, err := tx.Exec(ctx, "delete from schema_migrations where version::text = any (select split_part(stem, '_', 1) from unnest($1::text[]) stem)", pending)
	if err != nil {
		t.Fatalf("leave %v pending: %v", pending, err)
	}
	// The rollback of kindsRestatement deletes its own row.
	if want := int64(len(pending) - 1); deleted.RowsAffected() != want {
		t.Fatalf("%d of %v were applied and are pending now, want %d", deleted.RowsAffected(), pending, want)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Leave the read-role migration pending because its grants name columns the graph fixture omits.
func migrateGraphBeforeReaderGrant(t *testing.T, database *Store, pending ...string) {
	t.Helper()
	if err := database.migrateThrough(t.Context(), migrationsWithout(t, pending...), migrationBefore(t, readerGrantVersion)); err != nil {
		t.Fatalf("migrate before the read-role grants with %v pending: %v", pending, err)
	}
}

// migrationsWithout is the embedded set without every file of the migrations it names, each
// named by its file's stem (<version>_<name>), and without its baselines
// (pgmigrate.WithoutBaselines), since the database it stands for applied each file it holds; a
// baseline that covers a file it leaves out would also make Load refuse the set. It names at least
// one: the whole set is Store.Migrate's. A name that matches no file fails the test: such a set
// would be the whole set under another name.
func migrationsWithout(t *testing.T, names ...string) fstest.MapFS {
	t.Helper()
	if len(names) == 0 {
		t.Fatal("migrationsWithout names no migration to leave out: migrate the whole set with Store.Migrate")
	}
	embedded := pgmigrate.WithoutBaselines(migrationFiles, "migrations")
	entries, err := fs.ReadDir(embedded, "migrations")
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
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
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
// a finding's relations, newer tuples of a relation that retract it and assert it again, and
// tuples neither view answers - out of a node that is gone, one of them a block whose row stands,
// retracted, of a kind no class holds, a finding's mention, a mention no block_refs row names, and
// a value. A block's document_blocks row and its in_document tuple hold one time, as the block
// index writes them.
func writeEveryGraphEdgesArm(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	made := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	joined := made.Add(time.Minute)
	for _, node := range []struct{ kind, id, state string }{
		{"ask", restatedStoredAsk, "live"},
		{"comment", restatedStoredAnchored, "live"},
		{"comment", restatedStoredOwned, "live"},
		{"block", restatedStoredBlock, "live"},
		{"block", restatedGoneBlock, "gone"},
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
		"@joined", joined.Format(time.RFC3339),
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

		insert into comments (id, issue_key, author, body, anchor, created_at)
		values ('@anchoredComment', 'CORE-1', '{"kind":"user","id":"alice"}', 'anchored',
		        '{"artifact_id": "@spec", "mark_id": "m1"}', now());
		insert into comments (id, artifact_id, author, body, created_at)
		values ('@ownedComment', '@notes', '{"kind":"user","id":"alice"}', 'owned', now());
		insert into comments (id, issue_key, author, body, reply_to, answers, created_at)
		values ('@replyComment', 'CORE-1', '{"kind":"user","id":"alice"}', 'reply', '@anchoredComment', '@ownedComment', now());
		insert into comments (id, issue_key, author, body, ask_id, replies_to_block, created_at)
		values ('@askReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'about that part', '@partedAsk', 'ask/@partedAsk#b1', now());
		insert into comments (id, issue_key, author, body, replies_to_block, created_at)
		values ('@blockReply', 'CORE-1', '{"kind":"user","id":"alice"}', 'about that paragraph', 'comment/@ownedComment#b1', now());
		insert into comments (id, issue_key, author, body, anchor, node_kind, node_address, created_at)
		values ('@storedAnchored', 'CORE-1', '{"kind":"user","id":"alice"}', 'held anchored',
		        '{"artifact_id": "@spec"}', 'comment', '@storedAnchored', now());
		insert into comments (id, artifact_id, author, body, node_kind, node_address, created_at)
		values ('@storedOwned', '@notes', '{"kind":"user","id":"alice"}', 'held owned', 'comment', '@storedOwned', now());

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
		                             created_at, node_kind, node_address)
		values ('@spec', 'b2', 'CORE-1/spec#b2', 'paragraph', 'z', 'z', 1, now(), '@joined', 'block', 'CORE-1/spec#b2'),
		       ('@spec', 'b3', 'CORE-1/spec#b3', 'paragraph', 'z', 'z', 1, now(), '@joined', 'block', 'CORE-1/spec#b3');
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
		{"block", restatedGoneBlock, "in_document", "artifact", "CORE-1/spec", true, 0},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", true, 0},
		{"constraint", restatedConstraint, "part_of", "issue", "CORE-2", false, 0},
		{"comment", restatedStoredAnchored, "authored_by", "person", restatedAuthor, true, 0},
		{"block", restatedStoredBlock, "part_of", "block", "CORE-1/spec#b1", true, 0},
		{"block", restatedStoredBlock, "mentions", "issue", "CORE-1", true, 0},
		{"block", restatedFinding, "mentions", "issue", "CORE-2", true, 0},
		{"lens", restatedLens, "state", "value", "live", true, 0},
	} {
		at := made.Add(time.Duration(index+1) * time.Minute)
		if tuple.kind == "in_document" {
			at = joined
		}
		if _, err := tx.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			values ($1, $2, $3, $4, $5, $6, '{"kind":"user","id":"alice"}', 0, nullif($7::bigint, 0), $8)
		`, tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, at, tuple.sourceSeq, tuple.asserted); err != nil {
			t.Fatalf("write the tuple %s %s %s %s %s: %v", tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, err)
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

func graphEdgesInOrder(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select row(edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq)::text
		from graph_edges edge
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
