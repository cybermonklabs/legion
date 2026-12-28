package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type judgedEdge struct {
	children, parents []string
	on, why           string
	refused           bool
}

func (j judgedEdge) covers(child string, edge RowSecurityParent) bool {
	return slices.Contains(j.children, child) && slices.Contains(j.parents, edge.Table) && strings.Contains(edge.On, j.on) &&
		(!j.refused || edge.Required != "")
}

var judgedEdges = []judgedEdge{
	{
		children: []string{
			"check_state_sets", "check_states", "comment_fallback_copies", "document_search", "embedding_issue_sources", "event_write_ids",
			"going_request_posts", "issue_facts", "issue_filings", "issue_sessions", "issue_task_progress_rules", "message_send_request_keys",
			"question_document_revisions", "question_owner_revisions", "question_version_revisions", "reference_excerpt_freshness",
			"reference_excerpt_owed", "search_coverage_issues", "search_text_versions_spec", "user_agent_thread_dismissed",
		},
		parents: []string{"artifacts", "comments", "issues", "messages", "search_text_versions"},
		refused: true,
		why:     "the stamp refuses a row whose named parent is missing",
	},
	{
		children: []string{"comment_list_marks", "comment_watermarks", "issue_component_members"},
		parents:  []string{"artifacts", "issues"},
		why:      "the comment or the component choice that the row belongs to names the same document or issue by a foreign key",
	},
	{
		children: []string{"issue_facts", "issue_filings"},
		parents:  []string{"issues"},
		on:       "nullif(",
		why:      "a filer is an issue of the row's own project, and a root is an issue that the daemon or a parent link names once it exists",
	},
	{
		children: []string{"going_requests", "going_runs"},
		parents:  []string{"issues", "projects"},
		why:      "a request or a run that names nothing its writer can see keeps the keys that its writer decided",
	},
	{
		children: []string{"going_events", "going_request_sources", "search_items", "write_suggestions"},
		parents:  []string{"artifacts", "asks", "check_results", "comments", "components", "graph_nodes", "handoffs", "issues", "messages", "projects"},
		why:      "the server makes the row from an item that it has read, and the item gives the row the keys that its node holds",
	},
	{
		children: []string{"embedding_window_states", "embeddings"},
		parents:  []string{"issues"},
		why:      "the server makes an issue's copy from the stored issue",
	},
	{
		children: []string{"artifact_version_forms", "kept_delivery_expiries", "outbox_role_copy_expiries", "user_threads", "word_questions"},
		parents:  []string{"artifact_versions", "asks", "comments", "definitions", "events", "messages", "projects"},
		why:      "the server reads or writes the version, post, event or definition first, and takes the project from an item that it has read",
	},
	{
		children: []string{"search_text_versions"},
		parents:  []string{"projects"},
		why:      "the server makes a version from an event, whose project exists",
	},
	{
		children: []string{"request_keys"},
		parents:  []string{"request_key_steps"},
		why:      "a step comes after its key, and the step's insert stamps the key through its Changes",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"artifacts", "asks", "comments", "messages"},
		on:       "split_part(",
		why:      "the node of a block follows the item that holds the block",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"check_results", "components", "handoffs"},
		why:      "nothing writes a node of a result, a component or a handoff",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples", "message_block_refs", "refs", "workflow_tuples"},
		parents:  []string{"projects"},
		on:       "kind = 'project'",
		why:      "nothing writes a node of a project, and no reference or tuple can name one",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"projects"},
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		on:       "kind = 'artifact'",
		why:      "a document's address starts with its issue or its project, which is there before the document, and nothing deletes a project",
	},
	{
		children: []string{"graph_tuples"},
		parents:  []string{"projects"},
		on:       "t.who",
		why:      "a token can name a project that Dispatch gets later, and the item that the tuple speaks of shows its writer then too",
=======
		on:       "t.kind = 'artifact'",
		why:      "the server writes a document's node from the stored document, and a foreign key holds the project of a document",
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	},
	{
		children: []string{"graph_tuples", "refs"},
		parents:  []string{"artifacts", "asks", "check_results", "comments", "components", "graph_nodes", "handoffs", "issues", "messages"},
		on:       "t.from_id",
		why: "the server reads or writes the source of a link before the link: only the tuples of a delivery do not look for a comment's node, which the " +
			"transaction of the comment wrote. A session without a node gives a tuple the keys that the node takes",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_tuples", "message_block_refs", "refs", "workflow_tuples"},
		parents:  []string{"asks", "check_results", "comments", "handoffs", "messages"},
		on:       "t.to_id",
		why:      "the server draws the id of such an item in the transaction that writes it, so nothing earlier can name it",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_tuples", "message_block_refs", "refs"},
		parents:  []string{"graph_nodes"},
		on:       "case t.to_kind",
		why: "a link to an item takes its target from the item; of the nodes without an item, an interaction, a lens, a risk and a constraint " +
			"get a new uuid with their node, a link to a person or a role follows the node that its own writer states, " +
			"a session gives the same target without a node, a migration writes each supertag before its attributes, and nothing links to a page",
	},
	{
		children: []string{"workflow_tuples"},
		parents:  []string{"artifacts", "components", "graph_nodes"},
		on:       "t.to_id",
		why:      "a workflow tuple names only an issue, a handoff or a node of its own store",
	},
	{
		children: []string{"priority_tuples", "workflow_nodes", "workflow_tuples"},
		parents:  []string{"issues", "priority_nodes", "workflow_nodes"},
		why:      "a write reads the issue, and makes or reads each node, before it appends a tuple that names them",
	},
}

type foreignKey struct {
	Child, Parent string
	Joins         []string
}

func (key foreignKey) holds(child string, edge RowSecurityParent) bool {
	var joined []string
	for _, term := range conjuncts(edge.On) {
		joined = append(joined, joinedColumns(term, "t")...)
	}
	return key.Child == child && key.Parent == edge.Table &&
		!slices.ContainsFunc(key.Joins, func(join string) bool { return !slices.Contains(joined, join) })
}

// TestALateParentsInsertReachesItsRowsAlone names each edge that no foreign key orders and that the parent's insert passes
// no keys along, unless judgedEdges says why the edge needs neither. It also names each table there that no edge needs.
// A parent whose keys are fixed counts too, because its insert gives it its first ones.
func TestALateParentsInsertReachesItsRowsAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	rows, err := database.Pool.Query(t.Context(), `select child.relname::text, parent.relname::text,
			array(select held.attname::text || ' ' || named.attname::text
				from unnest(key.conkey, key.confkey) pair(child_column, parent_column)
				join pg_attribute held on held.attrelid = key.conrelid and held.attnum = pair.child_column
				join pg_attribute named on named.attrelid = key.confrelid and named.attnum = pair.parent_column)
		from pg_constraint key join pg_class child on child.oid = key.conrelid join pg_class parent on parent.oid = key.confrelid
		where key.contype = 'f' and not key.condeferrable and child.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[foreignKey])
	if err != nil {
		t.Fatal(err)
	}
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	for name, table := range classes {
		table.FixedKeys = ""
		classes[name] = table
	}
	judgedEdges := slices.Concat(judgedEdges, judgedRepositoryEdges)
	needed := make([][]string, len(judgedEdges))
	for _, child := range activePropagationTables(classes) {
		for _, parent := range slices.Sorted(maps.Keys(classes)) {
			for _, edge := range classes.liveEdges(parent, child) {
				if edge.Late && edge.LateWhen == "" || parent == "agent_sessions" ||
					slices.ContainsFunc(keys, func(key foreignKey) bool { return key.holds(child, edge) }) {
					continue
				}
				at := slices.IndexFunc(judgedEdges, func(judged judgedEdge) bool { return judged.covers(child, edge) })
				if at < 0 {
					t.Errorf("no foreign key and no reason: %s -> %s: %s", child, parent, edge.On)
					continue
				}
				needed[at] = append(needed[at], child, parent)
				if judgedEdges[at].refused && !classes.stampGuardsParent(child) {
					t.Errorf("the stamp of %s takes a row whose parent in %s is missing: %s", child, parent, edge.On)
				}
			}
		}
	}
	for at, judged := range judgedEdges {
		for _, table := range slices.Concat(judged.children, judged.parents) {
			if !slices.Contains(needed[at], table) {
				t.Errorf("no edge needs %s in the reason %q", table, judged.why)
			}
		}
	}
}
