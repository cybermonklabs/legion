package store

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// backlinkCountLastVersion is the last of the backlink count's migrations, which run from
// backlinkMarksVersion through it.
const backlinkCountLastVersion = 20261222200014

// backlinkCountMigrationFiles are the fifteen migrations of the backlink count, in the order a
// runner applies them: the tables, their two indexes and the functions, which lock no existing
// table above ACCESS SHARE, then each counted relation's four triggers, in the store's lock order,
// each migration taking SHARE ROW EXCLUSIVE on its relation alone, which `create trigger` takes.
var backlinkCountMigrationFiles = []migrationLockSpec{
	{"20261222200000_issue_backlink_counts.up.sql", map[string][]string{}, []string{"issue_backlink_count_definitions", "issue_backlink_issue_marks", "issue_backlink_mark_queue"}},
	{"20261222200001_issue_backlink_mark_graph_nodes_triggers.up.sql", map[string][]string{"graph_nodes": {"ShareRowExclusiveLock"}}, []string{"graph_nodes"}},
	{"20261222200002_issue_backlink_mark_issues_triggers.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}, []string{"issues"}},
	{"20261222200003_issue_backlink_mark_issue_links_triggers.up.sql", map[string][]string{"issue_links": {"ShareRowExclusiveLock"}}, []string{"issue_links"}},
	{"20261222200004_issue_backlink_mark_artifacts_triggers.up.sql", map[string][]string{"artifacts": {"ShareRowExclusiveLock"}}, []string{"artifacts"}},
	{"20261222200005_issue_backlink_mark_document_blocks_triggers.up.sql", map[string][]string{"document_blocks": {"ShareRowExclusiveLock"}}, []string{"document_blocks"}},
	{"20261222200006_issue_backlink_mark_block_refs_triggers.up.sql", map[string][]string{"block_refs": {"ShareRowExclusiveLock"}}, []string{"block_refs"}},
	{"20261222200007_issue_backlink_mark_comment_blocks_triggers.up.sql", map[string][]string{"comment_blocks": {"ShareRowExclusiveLock"}}, []string{"comment_blocks"}},
	{"20261222200008_issue_backlink_mark_comment_block_refs_triggers.up.sql", map[string][]string{"comment_block_refs": {"ShareRowExclusiveLock"}}, []string{"comment_block_refs"}},
	{"20261222200009_issue_backlink_mark_message_blocks_triggers.up.sql", map[string][]string{"message_blocks": {"ShareRowExclusiveLock"}}, []string{"message_blocks"}},
	{"20261222200010_issue_backlink_mark_message_block_refs_triggers.up.sql", map[string][]string{"message_block_refs": {"ShareRowExclusiveLock"}}, []string{"message_block_refs"}},
	{"20261222200011_issue_backlink_mark_ask_blocks_triggers.up.sql", map[string][]string{"ask_blocks": {"ShareRowExclusiveLock"}}, []string{"ask_blocks"}},
	{"20261222200012_issue_backlink_mark_ask_block_refs_triggers.up.sql", map[string][]string{"ask_block_refs": {"ShareRowExclusiveLock"}}, []string{"ask_block_refs"}},
	{"20261222200013_issue_backlink_mark_refs_triggers.up.sql", map[string][]string{"refs": {"ShareRowExclusiveLock"}}, []string{"refs"}},
	{"20261222200014_issue_backlink_mark_graph_tuples_triggers.up.sql", map[string][]string{"graph_tuples": {"ShareRowExclusiveLock"}}, []string{"graph_tuples"}},
}

// backlinkCountRelationOrder is the counted relations in the order their trigger migrations
// apply, each trigger migration's one locked table.
func backlinkCountRelationOrder() []string {
	order := make([]string, 0, len(backlinkCountMigrationFiles)-1)
	for _, spec := range backlinkCountMigrationFiles[1:] {
		order = append(order, spec.touched[0])
	}
	return order
}

// backlinkCountMarkTrigger is a mark trigger of the backlink count as a migration creates it, any
// of the four of a relation, and the relation it is on.
var backlinkCountMarkTrigger = regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?trigger\s+"?issue_backlink_mark_\w+"?\s.*?\bon\s+(?:only\s+)?(?:"?public"?\.)?"?(\w+)"?`)

// requireTheBacklinkCountMarksOneRelationAMigration reads every shipped migration and holds the
// ones that create a mark trigger of the backlink count to the trigger migrations of
// backlinkCountMigrationFiles, each creating the triggers of the one relation its spec locks and
// no other's: a migration that created the triggers of two relations would hold the first's
// SHARE ROW EXCLUSIVE while it waited for the second's, behind a writer that writes the two in the
// other order. It reads the statements and no database, so it fails such a migration wherever it
// is numbered and whatever order a server grants locks in.
func requireTheBacklinkCountMarksOneRelationAMigration(t *testing.T) {
	t.Helper()
	want := make(map[string]string, len(backlinkCountMigrationFiles)-1)
	for _, spec := range backlinkCountMigrationFiles[1:] {
		want[spec.file] = spec.touched[0]
	}
	var marking []string
	for _, migration := range shippedMigrations(t) {
		marked := map[string]bool{}
		for _, match := range backlinkCountMarkTrigger.FindAllStringSubmatch(pgmigrate.WithoutComments(migration.SQL), -1) {
			marked[strings.ToLower(match[1])] = true
		}
		if len(marked) == 0 {
			continue
		}
		marking = append(marking, migration.Name)
		relations := slices.Sorted(maps.Keys(marked))
		relation, specified := want[migration.Name]
		switch {
		case len(relations) > 1:
			t.Errorf("%s creates the backlink count's mark triggers of %d relations, %v: a migration that holds one counted relation's lock while it waits for another's waits on a writer that writes both in the other order",
				migration.Name, len(relations), relations)
		case specified && relations[0] != relation:
			t.Errorf("%s creates the backlink count's mark triggers of %s, want %s's", migration.Name, relations[0], relation)
		}
	}
	if specified := slices.Sorted(maps.Keys(want)); !slices.Equal(marking, specified) {
		t.Errorf("the shipped migrations that create the backlink count's mark triggers are %v, want the %d trigger migrations of backlinkCountMigrationFiles, %v",
			marking, len(specified), specified)
	}
}

// TestTheBacklinkCountMigrationsLockOneTableEach proves that each of the fifteen migrations of the
// backlink count locks at most one existing table above ACCESS SHARE and takes no ACCESS
// EXCLUSIVE lock on one, and that none waits for a reader that holds every counted relation, as a
// page's read of an issue's count does: by reading pg_locks while such a reader holds the fourteen
// (requireMigrationsTakeNoAccessExclusiveLock says how). It holds the modes above ACCESS SHARE on
// each existing table to the migration's exact set: none for 20261222200000, which creates its
// tables, their indexes and the functions, its foreign keys referencing a table it creates, and
// SHARE ROW EXCLUSIVE on its one relation for each of 20261222200001 to 20261222200014, which
// `create trigger` takes. First it holds every shipped migration that creates a mark trigger of the
// count to one relation (requireTheBacklinkCountMarksOneRelationAMigration).
func TestTheBacklinkCountMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireTheBacklinkCountMarksOneRelationAMigration(t)
	requireMigrationsTakeNoAccessExclusiveLock(t, backlinkMarksVersion, backlinkCountMigrationFiles, backlinkCountRelationOrder())
}

// RequireBacklinkCountsAreQAfterTheFill is set by backlink_count_fill_test.go, of package
// store_test, which can import refs where this package's own tests cannot, since refs imports the
// store: it registers this build's count definition over db, runs the definition's fill until it
// ends and its worker until it settles, and holds every stored count to Q.
var RequireBacklinkCountsAreQAfterTheFill func(t *testing.T, db *Store)

// backlinkCountWriterGroups are the acts that write the relations the backlink count reads, each
// with the counted relations one transaction of the act writes, the event's update of its owner's
// row in issues or artifacts among them: the writers of the count's matrix, grouped by act.
var backlinkCountWriterGroups = []struct {
	act       string
	relations []string
}{
	{"an issue's creation, with its blockers, its spec and the spec's blocks and references (api/issue_create.go)",
		[]string{"issues", "issue_links", "artifacts", "graph_nodes", "document_blocks", "block_refs", "refs", "graph_tuples"}},
	{"an issue's change or status step, with its blockers, the comment it leaves, the asks it restores and the documents it writes (api/issue_patch.go, api/status_change.go)",
		[]string{"issues", "issue_links", "comment_blocks", "comment_block_refs", "ask_blocks", "ask_block_refs", "refs", "graph_nodes", "graph_tuples", "artifacts", "document_blocks", "block_refs"}},
	{"an upload or a removal of a document (api/artifacts.go, api/artifact_removal.go)",
		[]string{"artifacts", "issues", "graph_nodes", "document_blocks", "block_refs", "refs", "graph_tuples"}},
	{"a document's version or its owed block index, with the settlement of its question blocks and its approval ask (docs/mutation.go, docs/block_index.go, docs/ask_blocks.go)",
		[]string{"graph_nodes", "document_blocks", "block_refs", "refs", "graph_tuples", "artifacts", "issues", "ask_blocks", "ask_block_refs"}},
	{"a comment's post, reply, edit, delete or suggestion, with the document it anchors on and a parent it re-indexes (api/comment_create.go, api/comment_actions.go)",
		[]string{"comment_blocks", "comment_block_refs", "refs", "graph_nodes", "graph_tuples", "issues", "artifacts", "document_blocks", "block_refs", "ask_blocks", "ask_block_refs"}},
	{"an issue message's post, reply, edit or delete, with a parent it re-indexes (api/messages.go, api/message_corrections.go)",
		[]string{"message_blocks", "message_block_refs", "refs", "graph_nodes", "graph_tuples", "issues"}},
	{"an ask's opening, rewording, answer or restoring, with the document it anchors on (api/asks.go, api/ask_transitions.go)",
		[]string{"ask_blocks", "ask_block_refs", "refs", "graph_nodes", "graph_tuples", "issues", "artifacts", "document_blocks", "block_refs"}},
}

// The rows the lock-order scenario's writes stand on: an issue's spec, and an item of each kind.
const (
	backlinkLockOrderSpec    = "7c0b8d2e-0101-4c6a-9a51-000000000001"
	backlinkLockOrderComment = "7c0b8d2e-0102-4c6a-9a51-000000000002"
	backlinkLockOrderMessage = "7c0b8d2e-0103-4c6a-9a51-000000000003"
	backlinkLockOrderAsk     = "7c0b8d2e-0104-4c6a-9a51-000000000004"
)

// backlinkLockOrderItems is each item kind's block table, its block refs table, the column that
// names the item, the item's id and whether its blocks record their revision.
var backlinkLockOrderItems = []struct {
	blocks, refs, column, id, kind string
	revisions                      bool
}{
	{"comment_blocks", "comment_block_refs", "comment_id", backlinkLockOrderComment, "comment", true},
	{"message_blocks", "message_block_refs", "message_id", backlinkLockOrderMessage, "message", false},
	{"ask_blocks", "ask_block_refs", "ask_id", backlinkLockOrderAsk, "ask", true},
}

// backlinkCountWrite is one statement that writes one counted relation, and a predicate that is
// true once its row has committed.
type backlinkCountWrite struct {
	statement lockOrderStatement
	written   string
}

// backlinkCountWriteOf is the write numbered n of relation: an insert of a row no other write
// of the scenario inserts, over the rows of backlinkLockOrderSeed, which takes ROW EXCLUSIVE on
// relation and changes no row another write holds. Where the relation is one an issue's count reads
// a link from, the row is a link into an issue (BCLO-1, or BCLO-<10+n>), so the write moves that
// issue's Q.
func backlinkCountWriteOf(relation string, n int) backlinkCountWrite {
	target := fmt.Sprintf("BCLO-%d", 10+n)
	write := func(insert, written string) backlinkCountWrite {
		return backlinkCountWrite{lockOrderStatement{"row of " + relation, insert, nil}, written}
	}
	switch relation {
	case "graph_nodes":
		return write(fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', 'bclo-spec#n%d', 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, n),
			fmt.Sprintf(`exists (select from graph_nodes where kind = 'block' and id = 'bclo-spec#n%d')`, n))
	case "issues":
		return write(fmt.Sprintf(`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ('BCLO-%[1]d', 'BCLO', %[1]d, 'Written %[1]d', 'BCLO-1', '{"kind":"user","id":"alice"}', '%08[1]d')`, 100+n),
			fmt.Sprintf(`exists (select from issues where key = 'BCLO-%d')`, 100+n))
	case "issue_links":
		return write(fmt.Sprintf(`insert into issue_links (issue_key, kind, target_key) values ('%s', 'blocked_by', 'BCLO-1')`, target),
			fmt.Sprintf(`exists (select from issue_links where issue_key = '%s' and target_key = 'BCLO-1')`, target))
	case "artifacts":
		return write(fmt.Sprintf(`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('BCLO-1', 'BCLO', 'written-%[1]d', 'written-%[1]d.md', 'doc', false, '{"kind":"user","id":"alice"}')`, n),
			fmt.Sprintf(`exists (select from artifacts where issue_key = 'BCLO-1' and slug = 'written-%d')`, n))
	case "document_blocks":
		return write(fmt.Sprintf(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ('%[1]s'::uuid, 'w%[2]d', 'bclo-spec#w%[2]d', 'paragraph', 'sha', 'excerpt', 1, now())`, backlinkLockOrderSpec, n),
			fmt.Sprintf(`exists (select from document_blocks where artifact_id = '%s'::uuid and block_id = 'w%d')`, backlinkLockOrderSpec, n))
	case "block_refs":
		return write(fmt.Sprintf(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ('%s'::uuid, 'b1', 'bclo-spec#b1', 'issue', '%s', 'mentions', 1)`, backlinkLockOrderSpec, target),
			fmt.Sprintf(`exists (select from block_refs where artifact_id = '%s'::uuid and to_id = '%s')`, backlinkLockOrderSpec, target))
	case "refs":
		return write(fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'bclo-source-%d', 'issue', 'BCLO-1', 'mentions')`, n),
			fmt.Sprintf(`exists (select from refs where from_kind = 'comment' and from_id = 'bclo-source-%d')`, n))
	case "graph_tuples":
		return write(fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', 'bclo-spec#b1', 'mentions', 'issue', '%s', now(), '{}', 0)`, target),
			fmt.Sprintf(`exists (select from graph_tuples where from_id = 'bclo-spec#b1' and to_id = '%s')`, target))
	}
	for _, item := range backlinkLockOrderItems {
		switch relation {
		case item.blocks:
			columns, values := "", ""
			if item.revisions {
				columns, values = ", changed_revision", ", 1"
			}
			return write(fmt.Sprintf(`insert into %[1]s (%[2]s, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at%[3]s)
				values ('%[4]s'::uuid, 'w%[5]d', '%[6]s/%[4]s#w%[5]d', %[5]d, 'paragraph', 'sha', 'excerpt', now(), now()%[7]s)`,
				item.blocks, item.column, columns, item.id, n, item.kind, values),
				fmt.Sprintf(`exists (select from %s where %s = '%s'::uuid and block_id = 'w%d')`, item.blocks, item.column, item.id, n))
		case item.refs:
			return write(fmt.Sprintf(`insert into %[1]s (%[2]s, block_id, from_node, to_kind, to_id, kind)
				values ('%[3]s'::uuid, 'b1', '%[4]s/%[3]s#b1', 'issue', '%[5]s', 'mentions')`, item.refs, item.column, item.id, item.kind, target),
				fmt.Sprintf(`exists (select from %s where %s = '%s'::uuid and to_id = '%s')`, item.refs, item.column, item.id, target))
		}
	}
	panic("no write of " + relation + ", a relation the backlink count does not read")
}

// backlinkLockOrderSeed is the rows every write of the lock-order scenario stands on, written
// before the count's migrations: project BCLO with issues BCLO-1 to BCLO-<issues>, BCLO-2 a child of
// BCLO-1 and BCLO-3 blocked by it, BCLO-3's node reserved for bob, so BCLO-1's count has a part of
// bob's; BCLO-1's spec with one block citing BCLO-2, in block_refs and as a tuple; a comment's
// mention of BCLO-2 in refs; and of each item kind an item on BCLO-1 with a first block citing
// BCLO-3. issues covers BCLO-<10+n> for every write's n.
func backlinkLockOrderSeed(issues int) []lockOrderStatement {
	const alice = `'{"kind":"user","id":"alice"}'`
	seed := []lockOrderStatement{
		{"the project", `insert into projects (key, name, default_assignee) values ('BCLO', 'Lock order', 'alice@d.example')`, nil},
		{"the issues", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'BCLO-' || n, 'BCLO', n, 'Lock order ' || n, case when n = 2 then 'BCLO-1' end, ` + alice + `, lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n`, []any{issues}},
		{"BCLO-3's blocker", `insert into issue_links (issue_key, kind, target_key) values ('BCLO-3', 'blocked_by', 'BCLO-1')`, nil},
		{"BCLO-3's node, reserved for bob", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'BCLO-3', 'issue', 'author', 'live', now(), '{"kind":"user","id":"bob"}', 0)`, nil},
		{"BCLO-1's spec", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'BCLO-1', 'BCLO', 'spec', 'spec.md', 'doc', true, ` + alice + `)`, []any{backlinkLockOrderSpec}},
		{"the spec's block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'b1', 'bclo-spec#b1', 'paragraph', 'sha', 'excerpt', 1, now())`, []any{backlinkLockOrderSpec}},
		{"the block's mention of BCLO-2", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'b1', 'bclo-spec#b1', 'issue', 'BCLO-2', 'mentions', 1)`, []any{backlinkLockOrderSpec}},
		{"the block's mention of BCLO-2 as a tuple", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('block', 'bclo-spec#b1', 'mentions', 'issue', 'BCLO-2', now(), '{}', 0)`, nil},
		{"a comment's mention of BCLO-2", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'bclo-source', 'issue', 'BCLO-2', 'mentions')`, nil},
		{"the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'BCLO-1', ` + alice + `, 'Lock order')`, []any{backlinkLockOrderComment}},
		{"the message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'BCLO-1', ` + alice + `, 'Lock order')`, []any{backlinkLockOrderMessage}},
		{"the ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'BCLO-1', ` + alice + `, 'Lock order?')`, []any{backlinkLockOrderAsk}},
	}
	for _, item := range backlinkLockOrderItems {
		columns, values := "", ""
		if item.revisions {
			columns, values = ", changed_revision", ", 1"
		}
		seed = append(seed,
			lockOrderStatement{"the " + item.kind + "'s first block", fmt.Sprintf(`
		insert into %[1]s (%[2]s, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at%[3]s)
		values ('%[4]s'::uuid, 'b1', '%[5]s/%[4]s#b1', 0, 'paragraph', 'sha', 'excerpt', now(), now()%[6]s)`,
				item.blocks, item.column, columns, item.id, item.kind, values), nil},
			lockOrderStatement{"the " + item.kind + " block's mention of BCLO-3", fmt.Sprintf(`
		insert into %[1]s (%[2]s, block_id, from_node, to_kind, to_id, kind)
		values ('%[3]s'::uuid, 'b1', '%[4]s/%[3]s#b1', 'issue', 'BCLO-3', 'mentions')`, item.refs, item.column, item.id, item.kind), nil})
	}
	return seed
}

// backlinkLockOrderPairs is each pair of counted relations that one of backlinkCountWriterGroups
// writes in one transaction, once each, in the order of order, the counted relations in the order
// their trigger migrations apply, with the two writes that take the pair in opposite orders: the
// held write, number 1, takes the pair's later relation first, and the other, number 2, its
// earlier one first.
func backlinkLockOrderPairs(t *testing.T, order []string) []lockOrderPair {
	t.Helper()
	place := make(map[string]int, len(order))
	for index, relation := range order {
		place[relation] = index
	}
	seen := map[[2]string]bool{}
	var pairs []lockOrderPair
	for _, group := range backlinkCountWriterGroups {
		for index, a := range group.relations {
			for _, b := range group.relations[index+1:] {
				if _, ok := place[a]; !ok {
					t.Fatalf("the writer group of %s names %s, which no migration of the backlink count marks", group.act, a)
				}
				if _, ok := place[b]; !ok {
					t.Fatalf("the writer group of %s names %s, which no migration of the backlink count marks", group.act, b)
				}
				earlier, later := a, b
				if place[a] > place[b] {
					earlier, later = b, a
				}
				tables := [2]string{earlier, later}
				if seen[tables] {
					continue
				}
				seen[tables] = true
				pairs = append(pairs, lockOrderPair{
					tables: tables,
					held:   backlinkLockOrderWrite("write that takes "+later+" first", 1, later, earlier),
					other:  backlinkLockOrderWrite("write that takes "+earlier+" first", 2, earlier, later),
				})
			}
		}
	}
	slices.SortFunc(pairs, func(x, y lockOrderPair) int {
		return cmp.Or(cmp.Compare(place[x.tables[0]], place[y.tables[0]]), cmp.Compare(place[x.tables[1]], place[y.tables[1]]))
	})
	return pairs
}

// backlinkLockOrderWrite is the write named name, numbered n, that writes first and then second.
func backlinkLockOrderWrite(name string, n int, first, second string) lockOrderWrite {
	a, b := backlinkCountWriteOf(first, n), backlinkCountWriteOf(second, n)
	return lockOrderWrite{name: name, first: a.statement, second: b.statement, committed: "select " + a.written + " and " + b.written}
}

// TestTheBacklinkCountMigrationsApplyBesideWritesInBothLockOrders proves that the fifteen
// migrations of the backlink count apply beside two writes that lock two counted relations in
// opposite orders, for each pair of counted relations one transaction of a writer writes, that
// neither write ever waits on a session that waits on it, and that no migration of the set locks
// both relations of a pair (requireMigrationsApplyBesideWritesInBothLockOrders says how). The pairs
// are those of backlinkCountWriterGroups, each act with the counted relations one transaction of
// it writes; each pair's two writes insert a row into each of its relations
// (backlinkCountWriteOf), one the later relation first and the other the earlier one first, over
// the rows of backlinkLockOrderSeed, on a database of the pair's own.
//
// The migrations commit one by one, so between two of them some counted relations carry their
// triggers and the rest do not, and a write of a relation with none leaves no mark. After each
// migration but the last, a write inserts a row into each of the fourteen relations, most of them
// links into an issue, so each step between two migrations holds writes some of whose marks are
// missing. Then the count's first definition is registered, as a server of this release registers
// it once it has migrated, its fill runs until it ends and its worker until it settles, and every
// stored count must be Q (RequireBacklinkCountsAreQAfterTheFill): no step leaves a write the
// stored counts miss.
//
// First it holds every shipped migration that creates a mark trigger of the count to one relation
// (requireTheBacklinkCountMarksOneRelationAMigration).
func TestTheBacklinkCountMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	if RequireBacklinkCountsAreQAfterTheFill == nil {
		t.Fatal("nothing lends this test the backlink count's fill: backlink_count_fill_test.go, of package store_test, sets RequireBacklinkCountsAreQAfterTheFill")
	}
	requireTheBacklinkCountMarksOneRelationAMigration(t)
	order := backlinkCountRelationOrder()
	steps := len(backlinkCountMigrationFiles) - 1
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "issue_backlink_counts",
		first:      backlinkMarksVersion,
		last:       backlinkCountLastVersion,
		count:      len(backlinkCountMigrationFiles),
		setup:      backlinkLockOrderSeed(10 + 10 + steps),
		pairs:      backlinkLockOrderPairs(t, order),
		between: func(step int) []lockOrderStatement {
			statements := make([]lockOrderStatement, 0, len(order))
			for _, relation := range order {
				statements = append(statements, backlinkCountWriteOf(relation, 10+step).statement)
			}
			return statements
		},
		settled: RequireBacklinkCountsAreQAfterTheFill,
	})
}
