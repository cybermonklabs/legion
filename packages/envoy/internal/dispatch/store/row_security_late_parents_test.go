//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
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
		why:      "a direct post names the post that it answers in one of two columns, and each has a foreign key",
	},
	{
		children: []string{"embedding_issue_sources"},
		parents:  []string{"issues"},
		why:      "its last writers read the issue first, and no server of this release stores a row in it",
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
		parents:  []string{"artifacts", "asks", "check_results", "comments", "components", "graph_nodes", "handoffs", "issues", "messages", "projects"},
		why:      "the server makes the row from an item that it has read, and the item gives the row the keys that its node holds",
	},
	{
		children: []string{"search_coverage_issues"},
		parents:  []string{"issues"},
		why:      "the refresh of an issue's coverage deletes the row of an issue that is absent",
	},
	{
		children: []string{"embedding_window_states", "embeddings"},
		parents:  []string{"issues"},
		why:      "the server makes an issue's copy from the stored issue",
	},
	{
		children: []string{"outbox_role_copy_expiries", "user_threads", "word_questions"},
		parents:  []string{"asks", "comments", "definitions", "events", "messages", "projects"},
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
		parents:  []string{"artifacts", "comments", "messages"},
		why:      "a block's vector and its state are made from the blocks of an item that the server has stored",
	},
	{
		children: []string{"comment_fallback_copies", "going_request_posts", "kept_delivery_expiries", "message_send_request_keys",
			"search_text_versions", "user_agent_comment_thread_dismissed", "user_agent_thread_dismissed"},
		parents: []string{"comments", "messages"},
		why:     "a copy, a post of a Going request, an expiry, a request key, a version and a dismissal name a comment or a message that the server has stored",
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
		children: []string{"priority_members"},
		parents:  []string{"issues"},
		on:       "p.key = t.",
		why:      "no insert of an issue passes its key on yet, so a row that names a missing issue stays closed until it is written again",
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
		on:       "t.kind = 'artifact'",
		why:      "the server writes a document's node from the stored document, and a foreign key holds the project of a document",
	},
	{
		children: []string{"graph_tuples"},
		parents:  []string{"projects"},
		on:       "t.who",
		why:      "a token can name a project that Dispatch gets later, and the item that the tuple speaks of shows its writer then too",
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
		why: "a link to an item takes its target from the item; of the nodes without an item, an interaction, a lens, a risk, a constraint, a requirement and a check " +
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
	{
		children: []string{"pull_request_heads", "pull_request_items"},
		parents:  []string{"issues"},
		on:       "t.item_claim_issue_keys",
		why:      "a claim names an issue that exists, and the insert of an issue settles the claims of each pull request that names it again",
	},
	{
		children: []string{"merge_window_stack_lending"},
		parents:  []string{"issues"},
		why:      "the merge window names only an issue that it has read",
	},
	{
		children: []string{"issues_never_appended"},
		parents:  []string{"issues"},
		why:      "a trigger on issues writes the row in the transaction that writes the issue",
	},
	{
		children: []string{"workflow_run_reports"},
		parents:  []string{"issues"},
		why:      "the launch that the report belongs to names the same issue by a foreign key",
	},
}

type foreignKey struct {
	Child, Parent string
	Joins         []string
}

func (key foreignKey) holds(child string, edge RowSecurityParent) bool {
	if key.Child != child || key.Parent != edge.Table {
		return false
	}
	var joined []string
	for _, term := range conjuncts(edge.On) {
		joined = append(joined, joinedColumns(term, "t")...)
	}
	return !slices.ContainsFunc(key.Joins, func(join string) bool { return !slices.Contains(joined, join) })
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
	classes := cloneRowSecurityClasses(RowSecurityClasses)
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
						changed.Table, changed.On, changed.LateWhen = parent, turned(changed.On), turned(changed.LateWhen)
						edges = append(edges, changed)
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

	messages := classes["messages"]
	messages.Changes = slices.Clone(messages.Changes)
	for index := range messages.Changes {
		messages.Changes[index].Late = false
	}
	classes["messages"] = messages
	if got, want := unexplained(), []string{"broadcasts -> messages: t.id = p.broadcast_id"}; !slices.Equal(got, want) {
		t.Errorf("control: with the Late of a broadcast forgotten the edges without a reason are %q, want %q", got, want)
	}
}

// TestARowThatNamesAParentInTextLocksItsName: a text can name an issue, a document, a component or a project before it is stored.
// Each edge that finds one by that name says by which text of the row, so the stamp takes the lock on the name.
func TestARowThatNamesAParentInTextLocksItsName(t *testing.T) {
	t.Parallel()
	found := map[string]bool{}
	for name, table := range RowSecurityClasses {
		for _, edge := range table.edges() {
			parent, named := parentsNamedInText[edge.Table]
			byName := strings.Replace(parent.stored, "held.", "p.", -1)
			if !named || !edge.Late || edge.Copy || !strings.Contains(edge.On, byName+" = ") {
				continue
			}
			found[edge.Table] = true
			if edge.Value == "" {
				t.Errorf("%s finds a row of %s by %q and names no Value, so its stamp takes no lock on it", name, edge.Table, edge.On)
			}
		}
	}
	for parent := range parentsNamedInText {
		if !found[parent] {
			t.Errorf("no table finds a row of %s by its name", parent)
		}
	}
}

// TestALinkAndTheItemThatItNamesMeetWhileTheItemIsStored stores a link and the item that it names in two transactions at once,
// in both orders. The link takes the item's project.
func TestALinkAndTheItemThatItNamesMeetWhileTheItemIsStored(t *testing.T) {
	t.Parallel()
	const link = `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind) select id, 'b', 'message/' || id || '#b', $1, $2, 'link' from messages`
	for _, item := range []struct{ table, kind, id, insert string }{
		{"issues", "issue", "KEYCASE-9", `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-9', 'SEEDB', 9, 'late', 'V', '{"kind":"user","id":"dave"}')`},
		{"artifacts", "artifact", "KEYCASE-2/late", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('KEYCASE-2', 'SEEDB', 'late', 'late.md', 'doc', '{"kind":"user","id":"dave"}')`},
		{"components", "component", "SEEDB/late", `insert into components (project_key, id, title, prose, snapshot_id, source_id) select 'SEEDB', 'late', 'Late', '', 900, id from architecture_sources`},
	} {
		for _, linkFirst := range []bool{true, false} {
			for _, control := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, link first %t, control %t", item.table, linkFirst, control), func(t *testing.T) {
					t.Parallel()
					ctx := testwait.Context(t)
					database := openTestStore(t)
					seedContentProjects(t, database)
					changeRow(t, database, `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('SEEDB', 'acme/widgets', 'main', 1, '{"kind":"user","id":"dave"}')`)
					changeRow(t, database, `insert into architecture_snapshots (id, project_key, commit, files) values (900, 'SEEDB', 'c1', '{}')`)
					changeRow(t, database, `insert into messages (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"dave"}', 'names an item')`)
					if control {
						changeRow(t, database, fmt.Sprintf(`drop trigger %[1]s_value_lock on %[1]s`, item.table))
					}
					first, firstPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					second, secondPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
					statements := []struct {
						sql  string
						args []any
					}{{link, []any{item.kind, item.id}}, {item.insert, nil}}
					if !linkFirst {
						slices.Reverse(statements)
					}
					ownerExec(t, first, statements[0].sql, statements[0].args...)
					stored := startRowSecurityStatement(t, ctx, second, statements[1].sql, statements[1].args...)
					err, early := awaitBlockedBy(t, database, firstPID, secondPID, stored)
					if early != control {
						t.Fatalf("the second statement answered before the first transaction ended: %t (%v), want %t", early, err, control)
					}
					if err := first.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if !early {
						if err := testwait.Receive(t, "the second statement", stored); err != nil {
							t.Fatal(err)
						}
					}
					if err := second.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					targets := rowsAsStored(t, database, `select unnest(target_project_keys) from message_block_refs where to_id = '`+item.id+`'`)
					if takes := slices.Contains(targets, "SEEDB"); takes == control {
						t.Errorf("the link targets %q, want the item's project: %t", targets, !control)
					}
				})
			}
		}
	}
}

func rowsAsStored(t *testing.T, database *Store, query string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return read
}
