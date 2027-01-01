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
}

func (j judgedEdge) covers(child string, edge RowSecurityParent) bool {
	return slices.Contains(j.children, child) && slices.Contains(j.parents, edge.Table) && strings.Contains(edge.On, j.on)
}

var judgedEdges = []judgedEdge{
	{
		children: []string{"comment_list_marks", "comment_watermarks"},
		parents:  []string{"artifacts", "issues"},
		why:      "the comment that the row belongs to names the same document or issue by a foreign key",
	},
	{
		children: []string{"comments"},
		parents:  []string{"comments"},
		on:       "t.answers = p.id or t.answers is null and t.reply_to = p.id",
		why:      "answers and reply_to are each a foreign key to comments, so the post that an answer names is there before it",
	},
	{
		children: []string{"event_write_ids"},
		parents:  []string{"issues"},
		why:      "the event that the row names holds the same issue by a foreign key",
	},
	{
		children: []string{"doc_room_state"},
		parents:  []string{"artifacts"},
		why: "the server draws a document's id in the transaction that stores the document, so no row names one before it is there. " +
			"No foreign key holds the row, because it outlives a document that is removed",
	},
	{
		children: []string{"issue_facts", "issue_filings"},
		parents:  []string{"issues"},
		on:       "nullif(",
		why:      "a row that names no issue takes the marker '!', and its next write after the issue exists takes it away",
	},
	{
		children: []string{"going_requests", "going_runs"},
		parents:  []string{"issues", "projects"},
		why:      "a request or a run that names nothing its writer can see keeps the keys that its writer decided",
	},
	{
		children: []string{"going_events", "going_request_sources", "search_items", "write_suggestions"},
		parents:  []string{"artifacts", "asks", "check_results", "comments", "components", "graph_nodes", "handoffs", "issues", "projects"},
		why:      "the server makes the row from an item that it has read, and the item gives the row the keys that its node holds",
	},
	{
		children: []string{"embedding_window_states", "embeddings"},
		parents:  []string{"issues"},
		why:      "the server makes an issue's copy from the stored issue",
	},
	{
		children: []string{"outbox_role_copy_expiries", "user_threads", "word_questions"},
		parents:  []string{"asks", "comments", "definitions", "events", "projects"},
		why:      "the server reads or writes the post, event or definition first, and takes the project from an item that it has read",
	},
	{
		children: []string{"check_state_sets", "check_states", "document_search", "question_document_revisions", "question_owner_revisions",
			"question_version_revisions", "reference_excerpt_freshness", "reference_excerpt_owed"},
		parents: []string{"artifacts"},
		why:     "a check, an index, a count and an excerpt are made from a document that the server has stored, in the same transaction or before",
	},
	{
		children: []string{"embedding_window_states", "embeddings"},
		parents:  []string{"artifacts", "comments"},
		why:      "a block's vector and its state are made from the blocks of an item that the server has stored",
	},
	{
		children: []string{"comment_fallback_copies", "going_request_posts", "kept_delivery_expiries",
			"search_text_versions", "user_agent_comment_thread_dismissed"},
		parents: []string{"comments"},
		why:     "a copy, a post of a Going request, an expiry, a version and a dismissal name a comment that the server has stored",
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
		children: []string{"embedding_issue_sources", "issue_facts", "issue_filings", "issue_sessions", "issue_task_progress_rules", "priority_members",
			"question_owner_revisions", "search_coverage_issues"},
		parents: []string{"issues"},
		on:      "p.key = t.",
		why:     "no insert of an issue passes its key on yet, so a row that names a missing issue stays closed until it is written again",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"artifacts", "asks", "comments"},
		on:       "split_part(",
		why:      "the node of a block follows the item that holds the block",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"check_results", "components", "handoffs"},
		why:      "nothing writes a node of a result, a component or a handoff",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples", "refs", "workflow_tuples"},
		parents:  []string{"projects"},
		on:       "kind = 'project'",
		why:      "nothing writes a node of a project, and no reference or tuple can name one",
	},
	{
		children: []string{"graph_nodes"},
		parents:  []string{"projects"},
		on:       "t.kind = 'artifact'",
		why:      "the server writes a document's node from the stored document, and a foreign key holds the project of a document",
	},
	{
		children: []string{"graph_tuples", "refs"},
		parents:  []string{"artifacts", "asks", "check_results", "comments", "components", "graph_nodes", "handoffs", "issues"},
		on:       "t.from_id",
		why: "the server reads or writes the source of a link before the link: only the tuples of a delivery do not look for a comment's node, which the " +
			"transaction of the comment wrote. A session without a node gives a tuple the keys that the node takes",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_tuples", "refs", "workflow_tuples"},
		parents:  []string{"asks", "check_results", "comments", "handoffs"},
		on:       "t.to_id",
		why:      "the server draws the id of such an item in the transaction that writes it, so nothing earlier can name it",
	},
	{
		children: []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_tuples", "refs"},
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

// turned is an edge of Changes as an edge of the row that takes the keys.
func turned(changing string, edge RowSecurityParent) RowSecurityParent {
	other := func(condition string) string {
		return rowAlias.ReplaceAllStringFunc(condition, func(alias string) string {
			if alias == "t." {
				return "p."
			}
			return "t."
		})
	}
	edge.Table, edge.On, edge.LateWhen = changing, other(edge.On), other(edge.LateWhen)
	return edge
}

// alwaysLate says that the parent's insert reaches every row that the edge joins. A LateWhen that only asks whether the
// parent's joined column is there leaves out none.
func alwaysLate(edge RowSecurityParent) bool {
	return edge.Late && (edge.LateWhen == "" || slices.ContainsFunc(joinedColumns(edge.On, "t"), func(pair string) bool {
		_, column, _ := strings.Cut(pair, " ")
		return edge.LateWhen == "p."+column+" is not null"
	}))
}

// TestALateParentsInsertReachesItsRowsAlone names each edge that no foreign key orders and that the parent's insert passes
// no keys along, unless judgedEdges says why the edge needs neither. An edge of Changes counts where the insert passes keys
// on along the Late ones alone (NarrowInsert). It also names each table there that no edge needs. A parent whose keys are
// fixed counts too, because its insert gives it its first ones. The control forgets the Late of one edge of Changes.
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
	classes := graphPropagationClasses()
	maps.DeleteFunc(classes, func(name string, _ RowSecurityTable) bool { return slices.Contains(messageTables, name) })
	for name, table := range classes {
		table.FixedKeys = ""
		classes[name] = table
	}
	needed := make([][]string, len(judgedEdges))
	unexplained := func() (found []string) {
		for _, child := range activePropagationTables(classes) {
			for _, parent := range slices.Sorted(maps.Keys(classes)) {
				edges := classes.liveEdges(parent, child)
				for _, changed := range classes[parent].Changes {
					if changed.Table == child && classes[parent].NarrowInsert {
						edges = append(edges, turned(parent, changed))
					}
				}
				for _, edge := range edges {
					if alwaysLate(edge) || parent == "agent_sessions" ||
						slices.ContainsFunc(keys, func(key foreignKey) bool { return key.holds(child, edge) }) {
						continue
					}
					at := slices.IndexFunc(judgedEdges, func(judged judgedEdge) bool { return judged.covers(child, edge) })
					if at < 0 {
						found = append(found, child+" -> "+parent+": "+edge.On)
						continue
					}
					needed[at] = append(needed[at], child, parent)
				}
			}
		}
		return found
	}
	for _, edge := range unexplained() {
		t.Errorf("no foreign key and no reason: %s", edge)
	}
	for at, judged := range judgedEdges {
		for _, table := range slices.Concat(judged.children, judged.parents) {
			if !slices.Contains(needed[at], table) {
				t.Errorf("no edge needs %s in the reason %q", table, judged.why)
			}
		}
	}

	comments := classes["comments"]
	comments.Changes = slices.Clone(comments.Changes)
	for index := range comments.Changes {
		comments.Changes[index].Late = false
	}
	classes["comments"] = comments
	if got, want := unexplained(), []string{"broadcasts -> comments: t.id = p.broadcast_id"}; !slices.Equal(got, want) {
		t.Errorf("control: with the Late of a broadcast forgotten the edges without a reason are %q, want %q", got, want)
	}
}
