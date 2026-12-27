package store

import (
	"fmt"
	"slices"
)

// RowSecurityClass says whose rows a relation of schema public holds, and so which row security it
// takes.
type RowSecurityClass string

const (
	// RowSecurityProject is a relation whose every row is one project's.
	RowSecurityProject RowSecurityClass = "project"
	// RowSecurityOwned is a relation whose row is one project's, or no project's and its owner's: a
	// session, a person or the deployment.
	RowSecurityOwned RowSecurityClass = "owned"
	// RowSecurityLink is a relation whose row names a second project beside its own project or owner,
	// or holds a copy of another project's words. A reader must see both.
	RowSecurityLink RowSecurityClass = "link"
	// RowSecurityServer is a relation the server keeps for its own work, whose rows name or quote rows
	// of any project. The read-only login reads none of it.
	RowSecurityServer RowSecurityClass = "server"
	// RowSecurityNone is a relation none of whose rows names or quotes a project's row.
	RowSecurityNone RowSecurityClass = "none"
)

// EveryProjectTarget is the reserved target marker that grants readability only to viewers who can
// see every project.
const EveryProjectTarget = "*"

// RowSecurityParent is a table a row takes its project from, and how the row names its row there.
type RowSecurityParent struct {
	Table string
	// On is the SQL condition that joins the row, t, to its parent's row, p.
	On string
	// Second says the row takes the parent's second project in place of its project.
	Second bool
	// Copy says this edge records the protection of copied words. Insert and replacement triggers
	// stamp the source's key, and the backfill reads it for an unfilled row. CopyKeys never refreshes
	// it when the source's key changes.
	Copy bool
	// Required is the SQL condition under which a missing named parent refuses a write.
	Required string
	// Late says that a row can be written before the parent's row, whose insert then passes its keys on.
	// A session needs no such mark, because each row can name a session before it is recorded.
	Late bool
	// LateWhen is the SQL condition on the parent's row alone, p, that limits Late. An empty one limits nothing.
	LateWhen string
}

// RowSecurityTable is one relation's entry in RowSecurityClasses.
type RowSecurityTable struct {
	Class RowSecurityClass
	// Key names the column that holds a row's project where it is not project_key. A table with a
	// project_key of another meaning keeps the row's project in subject_project.
	Key string
	// Parties names the column that holds the persons who may read a row of no project, where it is
	// not parties.
	Parties string
	// Parents are the rows that can give a row its project or its owner, in the order they are asked:
	// the first that has one gives it. A table with a key and no parent states its project itself.
	Parents []RowSecurityParent
	// Owner is the SQL that names the owner of a row, t, that no parent gives a project or an owner.
	Owner string
	// Writer says that a row no parent places takes the project of the credential that wrote it last.
	// Going requests and runs trust retained writer_decides: if the recorded writer and named parent have the same
	// project, a wrong true flag passes key equality and completeness. A restamp can make writer_origin agree too;
	// neither check proves which source supplied the original placement.
	Writer bool
	// Targets are the rows that can give a link its second project, asked as Parents are. A link that
	// names no project's row holds the empty string there.
	Targets []RowSecurityParent
	// EachTarget says that a link holds the project of every row that Targets reaches, in
	// target_project_keys, and not of the first, in target_project_key. A project that a row holds
	// there stays, so a writer can add one that no other row gives.
	EachTarget bool
	// EveryProjectWhen is an optional SQL Boolean expression over row t that adds the reserved '*'
	// target when true. The marker does not replace known project targets.
	EveryProjectWhen string
	// Holds says what a row of the server's own work names or quotes.
	Holds string
	// Requests says that a request reads or writes a relation of the server's own work, by name,
	// through a view or through a trigger.
	Requests bool
	// Owes says that any row is an unfinished repair of stored keys.
	Owes bool
	// PartitionOf names the partitioned table this one is a partition of, whose class it has.
	PartitionOf string
	// Retirable marks a partition that normal retention (DropTextTreePartitionsBelow) can detach and
	// drop after migration while its partitioned parent remains; it must still be inspected whenever present.
	Retirable bool
	// View says that the relation is a view, which has the class of the rows it shows.
	View bool
	// Unkeyed says that no migration has added the columns of the table's class yet.
	Unkeyed bool
	// TargetOnly keeps an Unkeyed relation's target columns current without deriving a source home for it or from it.
	// Ordinary links take no request policy; server indexes retain their deny-all request policies.
	TargetOnly bool
	// Source keeps stored source protection on a server index without exposing its rows directly.
	Source bool
	// WriterActor is the recorded actor expression used when a writer has no request settings.
	WriterActor string
	// Recipient is a person or session address whose eligible project and person are stamped.
	Recipient string
	// Changes names reverse dependencies refreshed after an insert or replacement of this row.
	Changes []RowSecurityParent
	// CustomKeyColumns are the stored keys of a specialized policy and stamper.
	CustomKeyColumns []RowSecurityColumn
	// CopyChanges names source-pointer columns whose replacement restamps copied protection.
	CopyChanges []string
	// Surface identifies the work surface that owns the relation; it does not decide access.
	Surface string
	// Activated says the surface's migration installs this relation's row-security contract.
	Activated           bool
	ParentGuard         bool
	sessionTuplesBefore bool
	// FixedKeys says why no write, request or background, changes a row's keys after its first ones. Such a row passes
	// its keys on at its insert alone, along the edges that are Late, and a stamp takes no lock that only orders it with
	// a change of those keys.
	FixedKeys string
	// GenericPlanStamp sets plan_cache_mode = force_generic_plan on the stamp only where a measurement requires it.
	GenericPlanStamp bool
	// GenericPlanPropagation sets plan_cache_mode = force_generic_plan on the propagation only where a measurement requires it.
	GenericPlanPropagation bool
	// KeyOrder is the order in which one write takes several rows of the table. It ends with the primary key, in the
	// key's own order. A column before the key is never null and never changes, and KeyOrderReason says why it is there.
	KeyOrder       []string
	KeyOrderReason string
	// LockOrder is the table's place in the order in which one write takes the rows of several tables. The tables without
	// one come after the rest, by name.
	LockOrder int
	// OrdersRestamp says that a propagation takes the table's rows in their KeyOrder before it stamps them again, although
	// they pass keys to no other rows: another writer takes several of them without a lock on the row they take keys from.
	OrdersRestamp bool
}

// Keyed says whether the table's class requires a project or owner key on each row.
func (t RowSecurityTable) Keyed() bool {
	if t.Source || len(t.CustomKeyColumns) != 0 {
		return true
	}
	switch t.Class {
	case RowSecurityProject, RowSecurityOwned, RowSecurityLink:
		return true
	default:
		return false
	}
}

// HasTargets says whether stored target protection is part of this relation's rule.
func (t RowSecurityTable) HasTargets() bool {
	return t.Class == RowSecurityLink || t.Source || t.EachTarget || len(t.Targets) != 0 || t.EveryProjectWhen != ""
}

// KeyColumn is the column that holds the project of a row of the table.
func (t RowSecurityTable) KeyColumn() string {
	if t.Key != "" {
		return t.Key
	}
	return "project_key"
}

// PartiesColumn is the column that holds the persons who may read a row of the table that is no
// project's.
func (t RowSecurityTable) PartiesColumn() string {
	if t.Parties != "" {
		return t.Parties
	}
	return "parties"
}

// TargetColumn is the column that holds the second project, or projects, of a link.
func (t RowSecurityTable) TargetColumn() string {
	if t.EachTarget {
		return "target_project_keys"
	}
	return "target_project_key"
}

// installed says whether the table has the columns that stamps, fills and propagation keep: its keys, or the targets
// alone of a TargetOnly table.
func (t RowSecurityTable) installed() bool {
	return t.Keyed() && !t.View && t.PartitionOf == "" && (t.TargetOnly || !t.Unkeyed && (t.Surface == "" || t.Activated))
}

// edges are the rows that a row of the table takes its stored keys from.
func (t RowSecurityTable) edges() []RowSecurityParent {
	if t.TargetOnly {
		return slices.Clone(t.Targets)
	}
	return slices.Concat(t.Parents, t.Targets)
}

// RowSecurityList is the class of each relation, by its name.
type RowSecurityList map[string]RowSecurityTable

// gives says whether an edge's parent holds the key that the edge takes. A TargetOnly parent holds only its targets.
func (l RowSecurityList) gives(edge RowSecurityParent) bool {
	above := l[edge.Table]
	return !above.Unkeyed || above.TargetOnly && edge.Second
}

// HoldsOwner says whether a row of the table can be no project's and have an owner in its place.
func (l RowSecurityList) HoldsOwner(name string) bool {
	table := l[name]
	if table.Source {
		return true
	}
	if table.Class != RowSecurityLink {
		return table.Class == RowSecurityOwned
	}
	return table.Owner != "" || slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool {
		return parent.Table != name && l.HoldsOwner(parent.Table)
	})
}

// KeyColumns are the columns that hold what a row of the table belongs to, by its class: its
// project; then its owner and the persons who may read it, where it can be no project's; then its
// second project, where it is a link. A TargetOnly table holds the last alone.
func (l RowSecurityList) KeyColumns(name string) []string {
	table := l[name]
	if len(table.CustomKeyColumns) != 0 {
		columns := make([]string, len(table.CustomKeyColumns))
		for i, column := range table.CustomKeyColumns {
			columns[i] = column.Name
		}
		return columns
	}
	if !table.Keyed() {
		return nil
	}
	var columns []string
	if !table.TargetOnly {
		columns = append(columns, table.KeyColumn())
		if l.HoldsOwner(name) {
			columns = append(columns, "owner", table.PartiesColumn())
		}
	}
	if table.HasTargets() {
		columns = append(columns, table.TargetColumn())
		columns = append(columns, "target_owner_required", "target_parties")
	}
	return columns
}

type from = []RowSecurityParent

func rowOf(table, on string) RowSecurityParent { return RowSecurityParent{Table: table, On: on} }

// uuidNamed is a condition on a column of the parent, p, that the row gives as text. A stamp reaches the parent only by
// an index on the column's own type, and a change of the parent reaches the row only by an index on the row's text, so
// it compares both. A text that is no UUID gives null, not an error, because an event's payload can hold any word.
func uuidNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = " + uuidOf(text)
}

func uuidOf(text string) string {
	return "(case when (" + text + ") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (" + text + ")::uuid end)"
}

// numberNamed is uuidNamed for a column of integers.
func numberNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = (case when (" + text + ") ~ '^-?[0-9]{1,18}$' then (" + text + ")::bigint end)"
}

func lateRowOf(table, on string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Late: true}
}

func requiredRowOf(table, on, required string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Required: required}
}

func issueOf(column string) RowSecurityParent {
	return requiredRowOf("issues", "p.key = t."+column, "t."+column+" is not null")
}

func documentOf(column string) RowSecurityParent {
	return requiredRowOf("artifacts", "p.id = t."+column, "t."+column+" is not null")
}

func projectDocumentOf(column string) RowSecurityParent {
	return rowOf("artifacts", "p.id = t."+column+" and p.session_id is null and p.project_key is not null")
}

func askOf(column string) RowSecurityParent {
	return requiredRowOf("asks", "p.id = t."+column, "t."+column+" is not null")
}

func commentOf(column string) RowSecurityParent {
	return requiredRowOf("comments", "p.id = t."+column, "t."+column+" is not null")
}

func messageOf(column string) RowSecurityParent {
	return requiredRowOf("messages", "p.id = t."+column, "t."+column+" is not null")
}

func sessionOf(column string) RowSecurityParent { return rowOf("agent_sessions", "p.id = t."+column) }

var repositoryOf = rowOf("repo_projects", "p.repo = lower(t.repo)")

func pullRequestOf(number string) RowSecurityParent {
	return secondProjectOf(rowOf("pull_request_heads", "p.number = t."+number+" and lower(p.repo) = lower(t.repo)"))
}

// A CI row names no pull request, only a commit, which is the head, now or before, of each pull
// request that the row is about. The numbers of the former heads come as one list, which an index
// on the number serves: a condition on each pull request would read all of the repository.
var headPullRequestsOf = secondProjectOf(rowOf("pull_request_heads", `lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))`))

var treeCheckMembersOf = secondProjectOf(rowOf("pull_request_heads", `lower(p.repo) = lower(t.repo) and p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))`))

func secondProjectOf(parent RowSecurityParent) RowSecurityParent {
	parent.Second = true
	return parent
}

func copiedRowOf(parent RowSecurityParent) RowSecurityParent {
	parent.Copy = true
	return parent
}

func copiedRowsOf(parents from) from {
	copied := make(from, len(parents))
	for index, parent := range parents {
		copied[index] = copiedRowOf(parent)
	}
	return copied
}

func secondProjectsOf(parents from) from {
	second := make(from, len(parents))
	for index, parent := range parents {
		second[index] = secondProjectOf(parent)
	}
	return second
}

var postOf = from{
	rowOf("comments", "t.post_kind = 'comment' and p.id = t.post_id"),
	rowOf("messages", "t.post_kind in ('message', 'broadcast') and p.id = t.post_id"),
}

func windowOwnerOf(column string) from {
	item := fmt.Sprintf("split_part(split_part(t.%s, '#', 1), '/', 2)", column)
	return from{
		rowOf("issues", "t.kind = 'issue' and p.key = t."+column),
		rowOf("artifacts", fmt.Sprintf("t.kind = 'document_block' and p.id::text = split_part(t.%s, '#', 1)", column)),
		rowOf("comments", "t.kind = 'comment_block' and p.id::text = "+item),
		rowOf("messages", "t.kind = 'message_block' and p.id::text = "+item),
		rowOf("asks", "t.kind = 'ask_part' and p.id::text = "+item),
	}
}

// lateItems are the tables of the items that a row can name before they are written, whether it can name their blocks
// then too, and the condition on a node, p, that it can name before the node is written.
type lateItems struct {
	tables []string
	blocks bool
	nodes  string
}

// itemRowsOf is the row that a kind and an id name, or the row that holds the block they name.
func itemRowsOf(kind, id string, late lateItems) from {
	edge := func(table, on string, isLate bool) RowSecurityParent {
		return RowSecurityParent{Table: table, On: on, Late: isLate && slices.Contains(late.tables, table)}
	}
	item := func(table, on string) RowSecurityParent { return edge(table, on, true) }
	holder := func(table, on string) RowSecurityParent { return edge(table, on, late.blocks) }
	block := fmt.Sprintf("t.%s in ('block', 'comment_block', 'ask_block', 'message_block')", kind)
	postOfBlock := func(post string) string {
		return fmt.Sprintf("%s and t.%s like '%s/%%' and p.id::text = split_part(split_part(t.%[2]s, '#', 1), '/', 2)", block, id, post)
	}
	return from{
		item("issues", fmt.Sprintf("t.%s = 'issue' and p.key = t.%s", kind, id)),
		item("artifacts", fmt.Sprintf("t.%s in ('artifact', 'document') and (p.ref_key = t.%[2]s or p.id::text = t.%[2]s)", kind, id)),
		holder("artifacts", fmt.Sprintf("%s and p.ref_key = split_part(t.%s, '#', 1)", block, id)),
		item("comments", fmt.Sprintf("t.%s = 'comment' and p.id::text = t.%s", kind, id)),
		holder("comments", postOfBlock("comment")),
		item("asks", fmt.Sprintf("t.%s = 'ask' and p.id::text = t.%s", kind, id)),
		holder("asks", postOfBlock("ask")),
		item("messages", fmt.Sprintf("t.%s = 'message' and p.id::text = t.%s", kind, id)),
		holder("messages", postOfBlock("message")),
		item("check_results", fmt.Sprintf("t.%s = 'result' and p.id::text = t.%s", kind, id)),
		item("components", fmt.Sprintf("t.%s = 'component' and p.project_key || '/' || p.id = t.%s", kind, id)),
		item("handoffs", fmt.Sprintf("t.%s = 'handoff' and ", kind)+uuidNamed("id", "t."+id)),
		item("projects", fmt.Sprintf("t.%s = 'project' and p.key = t.%s", kind, id)),
		item("agent_sessions", fmt.Sprintf("t.%s = 'session' and p.id = t.%s", kind, id)),
	}
}

func itemNamed(kind, id string) from { return itemNamedAfter(kind, id, lateItems{}) }

// itemLinked is itemNamed for a link that a text makes. A text can name an issue, a document, a component or a kind of lens
// by an address that nothing has yet, and the server draws the id of every other item.
func itemLinked(kind, id string) from {
	return itemNamedAfter(kind, id, lateItems{tables: []string{"issues", "artifacts", "components"}, blocks: true, nodes: "p.kind = 'lens_kind'"})
}

func itemNamedAfter(kind, id string, late lateItems) from {
	node := rowOf("graph_nodes", fmt.Sprintf("p.kind = case t.%[1]s when 'lens_block' then 'block' else t.%[1]s end and p.id = t.%[2]s", kind, id))
	node.Late, node.LateWhen = late.nodes != "", late.nodes
	return append(itemRowsOf(kind, id, late), node)
}

// The store's lock order writes the node of an item before the item's row. A role, and a request that names a project, can
// have a node before the project exists.
var nodeItemOf = append(itemRowsOf("kind", "id", lateItems{tables: []string{"issues", "artifacts", "comments", "asks", "messages"}}),
	lateRowOf("projects", "p.key = t.project_key"),
	lateRowOf("projects", "t.kind = 'role' and p.key = upper(substring(t.id from '^legion-([a-z][a-z0-9]{1,9})-.'))"),
)

// carriedPass is an earlier pass that a carried result copied its words from. The carry names the check and the commit
// alone, so it takes the protection of every pass there. The event of a result, not its time, orders two that ran at once.
const carriedPass = `t.carried_from is not null and p.check_artifact_id = t.check_artifact_id and p.check_block_id = t.check_block_id` +
	` and p.commit_sha = t.carried_from and p.verdict = 'pass'` +
	` and coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))`

const deploymentOwned = `'deployment'`

func actorOwner(column string) string {
	return fmt.Sprintf(`case t.%[1]s ->> 'kind' when 'session' then 'session:' || (t.%[1]s ->> 'id') when 'user' then 'person:' || (t.%[1]s ->> 'id') else 'deployment' end`, column)
}

var nodeOwner = `case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else ` + actorOwner("made_by") + ` end`

// RowSecurityClasses is the class of every table, partition and view of schema public, and where
// each table's rows take their project from. FillKeys and CopyKeys are made from it.
// TestEveryTableIsClassedForRowSecurity compares it with the catalog of a migrated database, so a
// migration that makes a relation adds its entry here.
var RowSecurityClasses = RowSecurityList{
	"architecture_snapshots":        {Class: RowSecurityProject},
	"architecture_sources":          {Class: RowSecurityProject},
	"check_state_serials":           {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"check_state_sets":              {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{documentOf("check_artifact_id")}},
	"check_states":                  {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{documentOf("check_artifact_id")}},
	"component_depends":             {Class: RowSecurityProject},
	"component_facts":               {Class: RowSecurityProject},
	"components":                    {Class: RowSecurityProject, KeyOrder: []string{"project_key", "id"}, LockOrder: 700},
	"core_outage_effects":           {Class: RowSecurityProject, Key: "project"},
	"core_outage_items":             {Class: RowSecurityProject, Key: "project"},
	"design_gate_changes":           {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"design_gate_publications":      {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"design_gates":                  {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"embedding_issue_sources":       {Class: RowSecurityProject, Parents: from{issueOf("key")}, Unkeyed: true},
	"event_write_ids":               {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"file_text":                     {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}},
	"handoffs":                      {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 800},
	"issue_component_members":       {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}},
	"issue_components":              {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"issue_external_links":          {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_facts":                   {Class: RowSecurityLink, Targets: from{issueOf("issue_key"), rowOf("issues", "p.key = nullif(t.root_key, '')")}, EachTarget: true, Surface: "content"},
	"issue_filings":                 {Class: RowSecurityLink, Targets: from{issueOf("issue_key"), rowOf("issues", "p.key = nullif(t.filer_issue, '')"), rowOf("issues", "p.key = nullif(t.root_key, '')")}, EachTarget: true, Surface: "content"},
	"issue_folds":                   {Class: RowSecurityProject, Surface: "relationships", Activated: true},
	"issue_last_event":              {Class: RowSecurityProject, Surface: "relationships", Activated: true},
	"issue_resolved":                {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, GenericPlanStamp: true},
	"issue_role_holders":            {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_role_session_holders":    {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_sessions":                {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"issue_task_progress_rules":     {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issues":                        {Class: RowSecurityProject, Surface: "issues", FixedKeys: "the project is part of the issue's key, is there from the insert, and searchlabel refuses code that updates it", KeyOrder: []string{"key"}, LockOrder: 40},
	"issues_never_appended":         {Class: RowSecurityProject, Parents: from{issueOf("key")}, Surface: "relationships", Activated: true},
	"legion_current":                {Class: RowSecurityProject, Key: "project"},
	"legion_event_cursors":          {Class: RowSecurityProject, Key: "project"},
	"legion_event_parts":            {Class: RowSecurityProject, Key: "project"},
	"legion_observations":           {Class: RowSecurityProject, Key: "project"},
	"legion_reads":                  {Class: RowSecurityProject, Key: "project"},
	"legion_settings":               {Class: RowSecurityProject, Key: "project"},
	"meaning_vectors":               {Class: RowSecurityProject},
	"meaning_vectors_default":       {Class: RowSecurityProject, PartitionOf: "meaning_vectors"},
	"near_copy_checks":              {Class: RowSecurityProject},
	"outbox_role_undelivered_notes": {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "live", KeyOrder: []string{"event_id", "role"}, LockOrder: 950},
	"priority_members":              {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, GenericPlanStamp: true},
	"project_access":                {Class: RowSecurityProject},
	"project_access_changes":        {Class: RowSecurityProject, Parents: from{rowOf("events", `p.id = t.event_id`)}, Unkeyed: true},
	"project_controllers":           {Class: RowSecurityProject},
	"project_privacy_acks":          {Class: RowSecurityProject},
	"project_privacy_preparations":  {Class: RowSecurityProject},
	"project_rank_orders":           {Class: RowSecurityProject},
	"project_role_holder_marks":     {Class: RowSecurityProject},
	"projects":                      {Class: RowSecurityProject, Key: "key", FixedKeys: "the key is the row's own name, is there from the insert, and searchlabel refuses code that updates it", KeyOrder: []string{"key"}, LockOrder: 20},
	"question_project_revisions":    {Class: RowSecurityProject},
	"related_checks":                {Class: RowSecurityProject},
	"repo_projects":                 {Class: RowSecurityProject, Key: "project", KeyOrder: []string{"repo"}, LockOrder: 2200},
	"search_coverage_issues":        {Class: RowSecurityProject, Parents: from{issueOf("key")}, Unkeyed: true},
	"search_term_stats":             {Class: RowSecurityProject},
	"search_term_totals":            {Class: RowSecurityProject},
	"search_text_versions":          {Class: RowSecurityProject, KeyOrder: []string{"kind", "id", "event_seq"}, LockOrder: 1800},
	"search_text_versions_spec":     {Class: RowSecurityProject, Parents: from{requiredRowOf("search_text_versions", "p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq", "true")}, Unkeyed: true},
	"spec_check_results":            {Class: RowSecurityProject},
	"spec_check_run_reads":          {Class: RowSecurityProject},
	"spec_sources":                  {Class: RowSecurityProject},
	"user_issue_state":              {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"user_threads":                  {Class: RowSecurityProject},
	"workflow_run_launch_seals":     {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true},
	"workflow_run_launches":         {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true},
	"workflow_run_reports":          {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true},

	"answer_agreements":              {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"artifact_deletions":             {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_retirements":           {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_reviews":               {Class: RowSecurityOwned, Parents: from{projectDocumentOf("artifact_id")}, Owner: actorOwner("actor"), Writer: true, WriterActor: "t.actor"},
	"artifact_version_counts":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_version_forms":         {Class: RowSecurityOwned, Parents: from{rowOf("artifact_versions", `p.id = t.version_id`)}, Unkeyed: true},
	"artifact_versions":              {Class: RowSecurityOwned, Parents: from{projectDocumentOf("artifact_id")}, Owner: `(select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id)`, Writer: true, WriterActor: "t.authors -> -1", KeyOrder: []string{"id"}, LockOrder: 200},
	"artifacts":                      {Class: RowSecurityOwned, Key: "subject_project", Parents: from{rowOf("projects", `p.key = t.project_key`), lateRowOf("artifact_versions", `t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id)`)}, Owner: `'session:' || t.session_id`, Writer: true, WriterActor: "t.created_by", KeyOrder: []string{"id"}, LockOrder: 300},
	"ask_block_state":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_block_texts":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_blocks":                     {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_followers":                  {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_rewrites":                   {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"asks":                           {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), projectDocumentOf("artifact_id")}, KeyOrder: []string{"id"}, LockOrder: 400},
	"branch_commits":                 {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"ci_check_map_heads":             {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"ci_check_maps":                  {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
<<<<<<< 05a4f6ee
	"ci_check_runs":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_check_suites":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_commit_statuses":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_workflow_jobs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_workflow_runs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"comment_block_state":            {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_block_texts":            {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_blocks":                 {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_fallback_copies":        {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_list_marks":             {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_mentions":               {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_thread_follows":         {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_watermarks":             {Class: RowSecurityOwned, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"ci_check_runs":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_check_suites":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_commit_statuses":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_workflow_jobs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_workflow_runs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"comment_block_state":            {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_block_texts":            {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_blocks":                 {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_fallback_copies":        {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_list_marks":             {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_mentions":               {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_thread_follows":         {Class: RowSecurityOwned, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_watermarks":             {Class: RowSecurityOwned, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
=======
	"ci_check_runs":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_check_suites":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_commit_statuses":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_workflow_jobs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"ci_workflow_runs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true},
	"comment_block_state":            {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_block_texts":            {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_blocks":                 {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_fallback_copies":        {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_list_marks":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
	"comment_mentions":               {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_thread_follows":         {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_watermarks":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
>>>>>>> origin/legion/i19-e812
	"commit_holds":                   {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"commit_pull_reads":              {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"decision_keeps":                 {Class: RowSecurityOwned, Parents: from{projectDocumentOf("artifact_id")}, Owner: `'person:' || t.kept_by`, Writer: true, Unkeyed: true},
	"definitions":                    {Class: RowSecurityOwned, Key: "project", Parents: from{askOf("ask_id"), projectDocumentOf("artifact_id")}, Owner: `'person:' || t.person`, Writer: true, WriterActor: "jsonb_build_object('kind', 'user', 'id', t.person)", KeyOrder: []string{"id"}, LockOrder: 1000},
<<<<<<< 05a4f6ee
	"delivery_changes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_pull_requests", `t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref`)), secondProjectOf(rowOf("delivery_runs", `t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref`)), rowOf("issues", `t.kind in ('issue_facts', 'issue_filings') and p.key = t.ref`), rowOf("projects", `t.kind in ('issue_facts', 'issue_filings') and p.key = t.repo`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_session_group_members": {Class: RowSecurityServer, Holds: "a session of any project and the group that holds it", Requests: true},
	"deploys":                        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"delivery_changes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_pull_requests", `t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref`)), secondProjectOf(rowOf("delivery_runs", `t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and p.run_id::text = t.ref`))}, Unkeyed: true},
	"delivery_session_group_members": {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"deploys":                        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id`))}, Unkeyed: true},
=======
	"delivery_changes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_pull_requests", `t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and `+numberNamed("number", "t.ref"))), secondProjectOf(rowOf("delivery_runs", `t.kind in ('run', 'run_job') and p.repo = t.repo and `+numberNamed("run_id", "t.ref")))}, Unkeyed: true},
	"delivery_session_group_members": {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"deploys":                        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `t.source = 'delivery_run' and p.repo = t.repo and p.run_id = t.run_id`))}, Unkeyed: true},
>>>>>>> origin/legion/i19-e812
	"doc_ask_block_authors":          {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_checkpoints":                {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"doc_closed_edit_sources":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_conditional_edit_queue":     {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_guarded_ranges":             {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_pending_authors":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_refused_clients":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_retired_clients":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_snapshots":                  {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"doc_updates":                    {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"document_block_texts":           {Class: RowSecurityOwned, Parents: from{copiedRowOf(rowOf("artifact_versions", `p.artifact_id = t.artifact_id and p.number = t.version`))}, Unkeyed: true},
	"document_block_versions":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"document_blocks":                {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"document_edit_notices":          {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"document_indexed_versions":      {Class: RowSecurityOwned, Parents: from{copiedRowOf(rowOf("artifact_versions", `p.artifact_id = t.artifact_id and p.number = t.version`))}, Unkeyed: true},
	"document_search":                {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"embedding_window_states":        {Class: RowSecurityLink, Parents: windowOwnerOf("owner_key"), Owner: deploymentOwned, Targets: secondProjectsOf(windowOwnerOf("owner_key")), EachTarget: true},
	"embeddings":                     {Class: RowSecurityLink, Parents: windowOwnerOf("id"), Owner: deploymentOwned, Targets: secondProjectsOf(windowOwnerOf("id")), EachTarget: true, KeyOrder: []string{"kind", "id"}, LockOrder: 13000, OrdersRestamp: true},
	"going_events":                   {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_requests", `p.id = t.request_id`)}), EachTarget: true},
	"going_plan_landings":            {Class: RowSecurityLink, Parents: from{requiredRowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`, "true")}, Targets: from{secondProjectOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)), copiedRowOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)), copiedRowOf(secondProjectOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)))}, EachTarget: true, CopyChanges: []string{"run_id", "plan", "row"}},
	"going_plan_rows":                {Class: RowSecurityLink, Parents: from{requiredRowOf("going_plans", `p.run_id = t.run_id and p.plan = t.plan`, "true")}, Targets: secondProjectsOf(from{rowOf("going_plans", `p.run_id = t.run_id and p.plan = t.plan`)}), EachTarget: true, KeyOrder: []string{"run_id", "plan", "row"}, LockOrder: 1600},
	"going_plans":                    {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true, KeyOrder: []string{"run_id", "plan"}, LockOrder: 1500},
	"going_request_posts":            {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, Targets: copiedRowsOf(from{commentOf("comment_id"), messageOf("message_id"), secondProjectOf(messageOf("message_id"))}), EachTarget: true, Changes: from{rowOf("going_requests", `p.id = t.request_id`)}, LockOrder: 1300},
	"going_request_sources":          {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_requests", `p.id = t.request_id`)}), EachTarget: true},
	"going_requests":                 {Class: RowSecurityLink, Parents: from{requiredRowOf("projects", `p.key = t.project`, "nullif(t.project, '') is not null")}, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Targets: copiedRowsOf(from{secondProjectOf(rowOf("going_request_posts", `p.request_id = t.id`))}), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1200},
	"going_run_events":               {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true},
	"going_run_steps":                {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true},
	"going_runs":                     {Class: RowSecurityLink, Parents: from{rowOf("issues", `p.key = t.context ->> 'issue'`), rowOf("projects", `p.key = t.context ->> 'project'`)}, Owner: `'person:' || t.author_login`, Writer: true, WriterActor: "jsonb_build_object('kind', 'user', 'id', t.author_login)", Targets: copiedRowsOf(from{rowOf("issues", `p.key = any(t.issues)`), rowOf("going_runs", `p.id = t.continues`), secondProjectOf(rowOf("going_runs", `p.id = t.continues`))}), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1400},
	"graph_nodes":                    {Class: RowSecurityLink, Key: "subject_project", Parties: "subject_parties", Parents: nodeItemOf, Owner: nodeOwner, Targets: secondProjectsOf(nodeItemOf), EachTarget: true, Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 10000, GenericPlanStamp: true, GenericPlanPropagation: true},
	"item_person_mentions":           {Class: RowSecurityOwned, Parents: from{commentOf("comment_id"), askOf("ask_id"), messageOf("message_id")}, Unkeyed: true},
	"kept_delivery_expiries":         {Class: RowSecurityOwned, Parents: postOf, Unkeyed: true},
	"merge_bot_groups":               {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_merges":               {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_queue_reads":          {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_run_causes":           {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_staging_cancels":      {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_staging_pushes":       {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_bot_stagings":             {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_window_code_owners":       {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_window_merge_groups":      {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"merge_window_repositories":      {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"message_block_state":            {Class: RowSecurityOwned, Parents: from{messageOf("message_id")}, Unkeyed: true},
	"message_blocks":                 {Class: RowSecurityOwned, Parents: from{messageOf("message_id")}, Unkeyed: true},
	"message_send_request_keys":      {Class: RowSecurityOwned, Parents: from{messageOf("message_id")}, Unkeyed: true},
	"outbox_role_copy_expiries":      {Class: RowSecurityOwned, Parents: from{rowOf("events", `p.id = t.event_id`)}, Unkeyed: true},
	"post_body_history":              {Class: RowSecurityOwned, Parents: from{copiedRowOf(commentOf("comment_id")), copiedRowOf(messageOf("message_id"))}, Unkeyed: true},
	"priority_nodes":                 {Class: RowSecurityOwned, Owner: deploymentOwned, Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 2600, GenericPlanStamp: true, GenericPlanPropagation: true},
	"push_waits":                     {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"question_document_revisions":    {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"question_owner_revisions":       {Class: RowSecurityOwned, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
	"question_version_revisions":     {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"reference_excerpt_freshness":    {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"reference_excerpt_owed":         {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"route_roster":                   {Class: RowSecurityOwned, Owner: deploymentOwned, Unkeyed: true},
	"search_term_queue":              {Class: RowSecurityOwned, Parents: copiedRowsOf(from{rowOf("comments", `t.kind = 'comment' and p.id = t.item_id`), rowOf("asks", `t.kind = 'ask' and p.id = t.item_id`), rowOf("messages", `t.kind = 'message' and p.id = t.item_id`), issueOf("issue_key"), documentOf("artifact_id")}), Unkeyed: true},
	"session_owners":                 {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"session_titles":                 {Class: RowSecurityOwned, Owner: `'session:' || t.session_id`, Writer: true, WriterActor: "t.writer_actor"},
	"user_agent_pin":                 {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_read":                {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_reply_read":          {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_state":               {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_thread_dismissed":    {Class: RowSecurityOwned, Parents: from{messageOf("message_id")}, Unkeyed: true},
	"user_ask_snooze":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"user_document_reads":            {Class: RowSecurityOwned, Parents: from{projectDocumentOf("artifact_id")}, Owner: `'person:' || t.login`, Writer: true, Unkeyed: true},
	"word_questions":                 {Class: RowSecurityOwned, Key: "project", Parents: from{rowOf("definitions", `t.source = 'define' and 'define:' || p.id::text = t.text_key and p.id = `+uuidOf("substr(t.text_key, 8)")), rowOf("events", `t.source = 'event' and p.id = t.event_id`), rowOf("projects", `p.key = t.project`)}, Owner: `case when t.person is null then 'deployment' else 'person:' || t.person end`},
	"workflow_nodes":                 {Class: RowSecurityOwned, Parents: from{rowOf("issues", `p.key = (select newest.to_id from public.workflow_tuples newest where newest.from_kind = t.kind and newest.from_id = t.id and newest.kind = 'part_of' and newest.to_kind = 'issue' order by newest.seq desc limit 1)`)}, Owner: actorOwner("made_by"), Writer: true, WriterActor: "t.made_by", Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 9000, GenericPlanStamp: true, GenericPlanPropagation: true},
	"workflow_tuples":                {Class: RowSecurityLink, Parents: from{rowOf("workflow_nodes", `p.kind = t.from_kind and p.id = t.from_id`)}, Owner: actorOwner("who"), Targets: append(from{rowOf("workflow_nodes", `p.kind = t.to_kind and p.id = t.to_id`), rowOf("handoffs", `t.to_kind = 'handoff' and `+uuidNamed("id", "t.to_id"))}, itemNamed("to_kind", "to_id")...), Changes: from{rowOf("workflow_nodes", `p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue'`)}, EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 11000, GenericPlanStamp: true, GenericPlanPropagation: true},

	"agent_sessions":                   {Class: RowSecurityOwned, Owner: `'session:' || t.id`, KeyOrder: []string{"id"}, LockOrder: 100},
	"ask_block_refs":                   {Class: RowSecurityLink, Parents: from{askOf("ask_id")}, Targets: itemLinked("to_kind", "to_id"), Unkeyed: true, LockOrder: 9200, GenericPlanStamp: true},
	"block_refs":                       {Class: RowSecurityLink, Parents: from{documentOf("artifact_id")}, Targets: itemLinked("to_kind", "to_id"), Unkeyed: true, LockOrder: 9300, GenericPlanStamp: true},
	"broadcasts":                       {Class: RowSecurityLink, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Targets: copiedRowsOf(from{rowOf("messages", `p.broadcast_id = t.id`), secondProjectOf(rowOf("messages", `p.broadcast_id = t.id`))}), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1900},
	"check_result_retractions":         {Class: RowSecurityLink, Parents: from{requiredRowOf("check_results", `p.id = t.result_id`, "true")}, Targets: from{secondProjectOf(rowOf("check_results", `p.id = t.result_id`))}, EachTarget: true},
<<<<<<< 05a4f6ee
	"check_results":                    {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{issueOf("check_issue_key"), documentOf("check_artifact_id")}, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 600},
	"ci_merged_head_runs":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pull_request")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"check_results":                    {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{issueOf("check_issue_key"), documentOf("check_artifact_id")}, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 600},
	"ci_merged_head_runs":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pull_request")}, Unkeyed: true},
=======
	"check_results":                    {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: append(from{issueOf("check_issue_key"), documentOf("check_artifact_id")}, copiedRowsOf(from{rowOf("check_results", carriedPass), secondProjectOf(rowOf("check_results", carriedPass))})...), EachTarget: true, KeyOrder: []string{"created_at", "id"}, KeyOrderReason: "a carry is written after the pass that it copies, so an earlier result is taken before the carries that take its keys", LockOrder: 600},
	"ci_merged_head_runs":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pull_request")}, Unkeyed: true},
>>>>>>> origin/legion/i19-e812
	"comment_block_refs":               {Class: RowSecurityLink, Parents: from{commentOf("comment_id")}, Targets: itemLinked("to_kind", "to_id"), Unkeyed: true, LockOrder: 9400, GenericPlanStamp: true},
	"comment_deliveries":               {Class: RowSecurityLink, Parents: from{copiedRowOf(commentOf("comment_id"))}, EachTarget: true, KeyOrder: []string{"comment_id", "target", "attempt"}, LockOrder: 2100},
	"comments":                         {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), projectDocumentOf("artifact_id")}, KeyOrder: []string{"id"}, LockOrder: 500, GenericPlanStamp: true, GenericPlanPropagation: true},
	"delivery_intents":                 {Class: RowSecurityLink, Parents: copiedRowsOf(postOf), Targets: copiedRowsOf(secondProjectsOf(postOf)), EachTarget: true},
<<<<<<< 05a4f6ee
	"delivery_pull_requests":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2400},
	"delivery_run_jobs":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_run_warnings":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_runs":                    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pr_number")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "run_id"}, LockOrder: 2500},
	"events":                           {Class: RowSecurityLink, Key: "subject_project", Parents: copiedRowsOf(from{rowOf("issues", `t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key'`), rowOf("issues", `t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'`), rowOf("projects", `p.key = t.project_key`), issueOf("issue_key"), projectDocumentOf("artifact_id"), rowOf("artifact_versions", `t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version'`), rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`)}), Owner: actorOwner("actor"), Writer: true, Targets: copiedRowsOf(from{secondProjectOf(rowOf("comments", `t.type like 'comment.%' and p.id::text = t.payload ->> 'id'`)), secondProjectOf(rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`))}), Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 1100, GenericPlanStamp: true},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"delivery_pull_requests":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, Unkeyed: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2400},
	"delivery_run_jobs":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, Unkeyed: true},
	"delivery_run_warnings":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, Unkeyed: true},
	"delivery_runs":                    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pr_number")}, Unkeyed: true, KeyOrder: []string{"repo", "run_id"}, LockOrder: 2500},
	"events":                           {Class: RowSecurityLink, Key: "subject_project", Parents: copiedRowsOf(from{rowOf("issues", `t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key'`), rowOf("issues", `t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'`), rowOf("projects", `p.key = t.project_key`), issueOf("issue_key"), projectDocumentOf("artifact_id"), rowOf("artifact_versions", `t.type = 'references.published' and p.artifact_id::text = t.payload ->> 'artifact_id' and p.number::text = t.payload ->> 'version'`), rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`)}), Owner: actorOwner("actor"), Writer: true, Targets: copiedRowsOf(from{secondProjectOf(rowOf("comments", `t.type like 'comment.%' and p.id::text = t.payload ->> 'id'`)), secondProjectOf(rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`))}), Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 1100, GenericPlanStamp: true},
=======
	"delivery_pull_requests":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, Unkeyed: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2400},
	"delivery_run_jobs":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, Unkeyed: true},
	"delivery_run_warnings":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, Unkeyed: true},
	"delivery_runs":                    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pr_number")}, Unkeyed: true, KeyOrder: []string{"repo", "run_id"}, LockOrder: 2500},
	"events":                           {Class: RowSecurityLink, Key: "subject_project", Parents: copiedRowsOf(from{rowOf("issues", `t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key'`), rowOf("issues", `t.type in ('step.recorded', 'plan.recorded') and p.key = t.payload ->> 'issue'`), rowOf("projects", `p.key = t.project_key`), issueOf("issue_key"), projectDocumentOf("artifact_id"), rowOf("artifact_versions", `t.type = 'references.published' and `+uuidNamed("artifact_id", "t.payload ->> 'artifact_id'")+` and `+numberNamed("number", "t.payload ->> 'version'")), rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`)}), Owner: actorOwner("actor"), Writer: true, Targets: copiedRowsOf(from{secondProjectOf(rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`))}), Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 1100, GenericPlanStamp: true},
>>>>>>> origin/legion/i19-e812
	"graph_tuples":                     {Class: RowSecurityLink, Parents: from{rowOf("graph_nodes", `t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id`), rowOf("agent_sessions", `t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)`), copiedRowOf(rowOf("graph_nodes", `t.to_kind = 'value' and p.kind = t.from_kind and p.id = t.from_id`))}, Owner: actorOwner("who"), Targets: append(itemLinked("to_kind", "to_id"), copiedRowOf(secondProjectOf(rowOf("graph_nodes", `p.kind = t.from_kind and p.id = t.from_id`)))), EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 12000, GenericPlanStamp: true},
	"issue_links":                      {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{issueOf("target_key")}, Unkeyed: true, Surface: "content"},
	"merge_bot_outcomes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_pull_request_claims":    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number"), rowOf("issues", `p.key = t.body_issue_key`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_staging_left":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number"), rowOf("issues", `p.key = t.issue_key`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_tells":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_tree_checks":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf, treeCheckMembersOf, pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_events":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_label_writes":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_stack_lending":       {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{rowOf("issues", `p.key in (t.lower_issue, t.lender_issue)`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"message_block_refs":               {Class: RowSecurityLink, Parents: from{messageOf("message_id")}, Targets: itemLinked("to_kind", "to_id"), Unkeyed: true, LockOrder: 9500, GenericPlanStamp: true},
	"message_deliveries":               {Class: RowSecurityLink, Parents: from{copiedRowOf(messageOf("message_id"))}, Targets: from{copiedRowOf(secondProjectOf(messageOf("message_id")))}, EachTarget: true, KeyOrder: []string{"message_id", "attempt"}, LockOrder: 2000},
	"messages":                         {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Recipient: "t.target", Targets: copiedRowsOf(from{rowOf("messages", `(t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to`), secondProjectOf(rowOf("messages", `(t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to`))}), EachTarget: true, Changes: from{rowOf("broadcasts", `p.id = t.broadcast_id`)}, KeyOrder: []string{"created_at", "id"}, KeyOrderReason: "a reply is written after the message it answers, so an earlier message is taken before the replies that take its keys", LockOrder: 900},
	"priority_tuples":                  {Class: RowSecurityLink, Parents: from{rowOf("issues", `t.from_kind = 'issue' and p.key = t.from_id`), rowOf("priority_nodes", `p.kind = t.from_kind and p.id = t.from_id`)}, Owner: deploymentOwned, Targets: from{rowOf("issues", `t.to_kind = 'issue' and p.key = t.to_id`), rowOf("priority_nodes", `p.kind = t.to_kind and p.id = t.to_id`)}, EachTarget: true, Unkeyed: true, GenericPlanStamp: true},
	"pull_request_attribution_moves":   {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{rowOf("issues", `p.key in (t.from_key, t.to_key)`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_event_window_checks": {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_former_heads":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_heads":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2300},
	"pull_request_link_reads":          {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_reads_owed":          {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_reviews":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_window_checks":       {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_window_facts":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_window_files":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"refs":                             {Class: RowSecurityLink, Parents: itemNamed("from_kind", "from_id"), Owner: deploymentOwned, Targets: itemLinked("to_kind", "to_id"), EachTarget: true, Unkeyed: true, LockOrder: 9100, GenericPlanStamp: true},
	"search_opened_hits":               {Class: RowSecurityLink, CustomKeyColumns: searchRecordKeyColumns},
	"search_records":                   {Class: RowSecurityLink, CustomKeyColumns: searchRecordKeyColumns},
	"write_suggestions":                {Class: RowSecurityLink, Parents: from{issueOf("source_issue_key"), documentOf("source_artifact_id"), askOf("source_ask_id")}, Targets: append(from{issueOf("suggested_issue_key"), rowOf("projects", `p.key = t.suggested_project_key`)}, itemNamed("suggested_kind", "suggested_id")...), EachTarget: true},

	"agent_tokens":                         {Class: RowSecurityServer, Holds: "the projects that a token is held to", Requests: true},
	"question_document_removals":           {Class: RowSecurityServer, Holds: "actual removed artifact identities and their removal transactions", Surface: "content", Activated: true},
	"backlink_count_epochs":                {Class: RowSecurityServer, Holds: "the epoch that a change to an ask's counts of any project advances", Requests: true},
	"backlink_counts":                      {Class: RowSecurityServer, Holds: "the counts of references to an ask, and the projects and authors of what refers to it", Requests: true},
	"backlink_marks":                       {Class: RowSecurityServer, Holds: "an ask whose counts changed", Requests: true},
	"backlink_pending":                     {Class: RowSecurityServer, Holds: "an item or a document whose references a count still owes", Requests: true},
	"block_grammar_owed":                   {Class: RowSecurityServer, Holds: "an item whose blocks a worker owes a read", Requests: true},
	"check_run_post_attempts":              {Class: RowSecurityServer, Holds: "a repository, a commit and a check"},
	"check_run_verdicts":                   {Class: RowSecurityServer, Holds: "a repository, a commit and a check's title"},
	"check_states_owed":                    {Class: RowSecurityServer, Holds: "an issue whose check states a worker owes a read", Requests: true},
	"ci_event_parked":                      {Class: RowSecurityServer, Holds: "a GitHub event, with its text"},
	"ci_head_evidence":                     {Class: RowSecurityServer, Holds: "a repository and a commit", Requests: true},
	"ci_lane_covers":                       {Class: RowSecurityServer, Holds: "a repository and a commit", Requests: true},
	"ci_lane_head_holds":                   {Class: RowSecurityServer, Holds: "a repository and a commit", Requests: true},
	"ci_receipt_debts":                     {Class: RowSecurityServer, Holds: "a repository, a commit and a check", Requests: true},
	"ci_reconcile_passes":                  {Class: RowSecurityServer, Holds: "the repository that a pass reached", Requests: true},
	"delivery_changes_pending":             {Class: RowSecurityServer, Holds: "a repository and a ref", Requests: true},
	"delivery_owed_envelopes":              {Class: RowSecurityServer, Holds: "a GitHub event, with its text"},
	"delivery_rank_issue_revisions":        {Class: RowSecurityServer, Holds: "an issue", Requests: true},
	"delivery_rank_project_revisions":      {Class: RowSecurityServer, Holds: "a project", Requests: true},
	"delivery_reconcile_progress":          {Class: RowSecurityServer, Holds: "the repositories that a pass covers", Requests: true},
	"delivery_session_groups":              {Class: RowSecurityServer, Holds: "a group's name, which can be a session's title, and the sessions that made it", Requests: true},
	"delivery_settings":                    {Class: RowSecurityServer, Holds: "the repositories that deliveries leave out", Requests: true},
	"doc_compaction_owed":                  {Class: RowSecurityServer, Holds: "a document that a worker owes a compaction", Requests: true},
	"doc_settlements_pending":              {Class: RowSecurityServer, Holds: "a document whose settlement is owed, and who last edited it", Requests: true},
	"document_search_backfill":             {Class: RowSecurityServer, Holds: "the document that a fill reached", Requests: true},
	"dpop_proofs":                          {Class: RowSecurityServer, Holds: "a request's URL", Requests: true},
	"embeddings_project_key_backfill":      {Class: RowSecurityServer, Holds: "the item that a fill reached", Requests: true},
	"github_read_attempts":                 {Class: RowSecurityServer, Holds: "a read of a repository, with the error that quotes it", Requests: true},
	"github_read_claims":                   {Class: RowSecurityServer, Holds: "a repository", Requests: true},
	"github_reader_proofs":                 {Class: RowSecurityServer, Holds: "a repository and a person", Requests: true},
	"github_repository_generations":        {Class: RowSecurityServer, Holds: "a repository", Requests: true},
	"github_repository_identity_cursor":    {Class: RowSecurityServer, Holds: "the repository name that a background identity pass reached"},
	"github_repository_observations":       {Class: RowSecurityServer, Holds: "provider evidence of repository names and identities"},
	"github_repository_visibility":         {Class: RowSecurityServer, Holds: "a repository", Requests: true},
	"github_snippet_files":                 {Class: RowSecurityServer, Holds: "a repository, a path and the file's text", Requests: true},
	"github_snippet_refs":                  {Class: RowSecurityServer, Holds: "a repository and a path", Requests: true},
	"going_run_grants":                     {Class: RowSecurityServer, Holds: "a run, and the person and the token it acts for", Requests: true},
	"issue_facts_computed":                 {Class: RowSecurityServer, Holds: "a project", Requests: true},
	"issue_resolved_fill":                  {Class: RowSecurityServer, Holds: "the issue that a fill reached"},
	"issue_sessions_fill":                  {Class: RowSecurityServer, Holds: "the issue that a fill reached", Requests: true},
	"key_fill_control":                     {Class: RowSecurityServer, Holds: "whether the background key fill is paused", Requests: true, Surface: "content", Activated: true},
	"key_fills":                            {Class: RowSecurityServer, Holds: "the row that a key fill reached", Requests: true},
	"live_undelivered_marks_owed":          {Class: RowSecurityServer, Holds: "a late-marked undelivered summary whose copied protection is owed a repair", Owes: true},
	"meaning_vectors_fill":                 {Class: RowSecurityServer, Holds: "the item that a fill reached", Requests: true},
	"meaning_vectors_owner_repairs":        {Class: RowSecurityServer, Holds: "an item whose vectors a worker owes a repair", Requests: true},
	"merge_bot_judgements":                 {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_outcome_claims":             {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_runner_events":              {Class: RowSecurityServer, Holds: "a CI run"},
	"merge_bot_runner_events_parked":       {Class: RowSecurityServer, Holds: "a runner's event, with its text"},
	"merge_bot_staging_claims":             {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_staging_prefixes":           {Class: RowSecurityServer, Holds: "a repository and the pull requests of a staging, until the table is dropped", Requests: true},
	"merge_bot_tree_claims":                {Class: RowSecurityServer, Holds: "a repository"},
	"merge_group_cancel_calls":             {Class: RowSecurityServer, Holds: "a repository and a CI run"},
	"merge_group_cancel_events":            {Class: RowSecurityServer, Holds: "a repository, a branch and a commit"},
	"merge_group_cancel_runs":              {Class: RowSecurityServer, Holds: "a repository, a branch and a CI run"},
	"merge_window_base_force_pushes":       {Class: RowSecurityServer, Holds: "a repository and a branch", Requests: true},
	"merge_window_base_moves_owed":         {Class: RowSecurityServer, Holds: "a repository and a branch"},
	"merge_window_decision_inputs":         {Class: RowSecurityServer, Holds: "a repository"},
	"merge_window_decisions":               {Class: RowSecurityServer, Holds: "a repository and a pull request"},
	"merge_window_dispatch_changes":        {Class: RowSecurityServer, Holds: "an issue, a repository and a pull request", Requests: true},
	"merge_window_event_gaps":              {Class: RowSecurityServer, Holds: "a repository"},
	"merge_window_event_positions":         {Class: RowSecurityServer, Holds: "a repository"},
	"merge_window_file_failures":           {Class: RowSecurityServer, Holds: "a repository and a pull request"},
	"merge_window_mergeable_attempts":      {Class: RowSecurityServer, Holds: "a repository and a pull request"},
	"merge_window_passes":                  {Class: RowSecurityServer, Holds: "a repository"},
	"merge_window_post_attempts":           {Class: RowSecurityServer, Holds: "a repository and a commit"},
	"merge_window_queues":                  {Class: RowSecurityServer, Holds: "a repository and the pull requests of its queue, until the table is dropped", Requests: true},
	"merge_window_readiness_check_runs":    {Class: RowSecurityServer, Holds: "a repository, a commit and a check"},
	"merge_window_readiness_policy_fences": {Class: RowSecurityServer, Holds: "a repository and a ruleset"},
	"merge_window_reconcile_attempts":      {Class: RowSecurityServer, Holds: "a repository"},
	"merge_window_repairs":                 {Class: RowSecurityServer, Holds: "a repository and a pull request"},
	"merge_window_verdicts":                {Class: RowSecurityServer, Holds: "a repository, a commit and a check's title"},
	"new_issue_settings":                   {Class: RowSecurityServer, Holds: "a session", Requests: true},
	"podview_metric_cache":                 {Class: RowSecurityServer, Holds: "session metric snapshots and the sessions whose metrics readers requested", Requests: true},
	"priority_members_fields_fill":         {Class: RowSecurityServer, Holds: "the issue that a fill reached"},
	"priority_members_fill":                {Class: RowSecurityServer, Holds: "the issue that a fill reached"},
	"priority_members_order_fill":          {Class: RowSecurityServer, Holds: "the issue that a fill reached"},
	"pull_request_closes":                  {Class: RowSecurityServer, Holds: "a repository, a pull request and its issue"},
	"pull_request_deploys":                 {Class: RowSecurityServer, Holds: "a repository and a pull request, until the table is dropped", Requests: true},
	"pull_request_item_claim_marks":        {Class: RowSecurityServer, Holds: "a pull request whose item claims need settlement and retained head provenance", Requests: true, Owes: true},
	"pull_request_item_heads":              {Class: RowSecurityServer, Holds: "a repository, a pull request and its retained head commits and branches", Requests: true, KeyOrder: []string{"repo", "number", "head_sha", "head_ref", "read_via"}, LockOrder: 2360},
	"pull_request_items":                   {Class: RowSecurityServer, Holds: "a repository, a pull request and its retained item-claim issues", Requests: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2350},
	"pull_request_moves_owed":              {Class: RowSecurityServer, Holds: "a repository and a pull request", Requests: true},
	"pull_request_texts":                   {Class: RowSecurityServer, Holds: "a pull request's title, body and commit messages, until the table is dropped"},
	"push_deliveries":                      {Class: RowSecurityServer, Holds: "an ask, a person and a device's endpoint", Requests: true},
	"push_subscriptions":                   {Class: RowSecurityServer, Holds: "a person's device, with its endpoint and keys", Requests: true},
	"reference_excerpt_backoff":            {Class: RowSecurityServer, Holds: "a document", Requests: true},
	"refs_decisions_forms_owed":            {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_decisions_forms_seed_owed":       {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_forms_owed":                      {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_grammar_owed":                    {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_one_source_owed":                 {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_one_source_seed_cursor":          {Class: RowSecurityServer, Holds: "the item that a seed reached"},
	"refs_one_source_seed_owed":            {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_result_forms_owed":               {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"refs_store_forms_owed":                {Class: RowSecurityServer, Holds: "an item whose references a worker owes a read", Requests: true},
	"request_key_steps":                    {Class: RowSecurityServer, Holds: "the rows that a keyed request wrote", Requests: true, KeyOrder: []string{"login", "idempotency_key", "id"}, LockOrder: 1700},
	"request_keys":                         {Class: RowSecurityServer, Holds: "a request's path, and its answer's bytes", Requests: true},
	"route_roster_session_projects":        {Class: RowSecurityServer, Holds: "the projects of each session, until the table is dropped", Requests: true},
	"search_builtin_ranking":               {Class: RowSecurityServer, Holds: "that a boot ranked keyword search with PostgreSQL's built-in text search", Surface: "relationships", Activated: true},
	"search_coverage_counts":               {Class: RowSecurityServer, Holds: "totals over every project", Requests: true},
	"search_coverage_deltas":               {Class: RowSecurityServer, Holds: "changes to the totals over every project", Requests: true},
	"search_coverage_filled":               {Class: RowSecurityServer, Holds: "whether the totals over every project are complete", Requests: true},
	"search_items":                         {Class: RowSecurityServer, Key: "subject_project", Source: true, Parents: searchItemParents(), Targets: secondProjectsOf(searchItemParents()), EachTarget: true, Holds: "the names and the text of every project's items", Requests: true},
	"search_items_bm25_terms":              {Class: RowSecurityServer, Holds: "the words of a search_items row", Requests: true},
	"search_items_bm25_terms_fill":         {Class: RowSecurityServer, Holds: "the item that a fill reached"},
	"search_items_fill":                    {Class: RowSecurityServer, Holds: "the item that a fill reached", Requests: true},
	"search_items_queue":                   {Class: RowSecurityServer, Holds: "an item that the search index owes a read", Requests: true},
	"session_history_complete":             {Class: RowSecurityServer, Holds: "from when the record of every session's use is complete", Requests: true, Surface: "content", Activated: true},
	"session_moves":                        {Class: RowSecurityServer, Holds: "a session, its person and its Sandbox", Requests: true},
	"session_projects":                     {Class: RowSecurityServer, Holds: "a session and a project it wrote in, until the table is dropped", Requests: true},
	"session_reached_projects":             {Class: RowSecurityServer, Holds: "a session and a project it read, until the table is dropped", Requests: true},
	"session_titles_backfill":              {Class: RowSecurityServer, Holds: "the session that a fill reached", Requests: true},
	"session_tuple_marks":                  {Class: RowSecurityServer, Holds: "the session whose tuple keys need a walk, and the committed index cursor", Requests: false, Owes: true, KeyOrder: []string{"session_id"}, LockOrder: 150},
	"task_progress_owed":                   {Class: RowSecurityServer, Holds: "an issue whose progress a worker owes a count", Requests: true},
	"text_tree_rebuild":                    {Class: RowSecurityServer, Holds: "the text that a rebuild reached", Requests: true},
	"text_trees":                           {Class: RowSecurityServer, Holds: "parsed text; requests read only authorized hashes through dispatch_read_display_trees", Requests: true},
	"text_trees_legacy":                    {Class: RowSecurityServer, Holds: "a text, as its parsed tree", Requests: true, PartitionOf: "text_trees", Retirable: true},
	"word_records_cursor":                  {Class: RowSecurityServer, Holds: "the event that a pass reached"},
	"writing_check_events":                 {Class: RowSecurityServer, Holds: "a write that the writing checks judged, with its actor and project", Requests: true},

	"access_events_scrubbed":                   {Class: RowSecurityNone},
	"access_group_members":                     {Class: RowSecurityNone},
	"access_groups":                            {Class: RowSecurityNone},
	"agent_read_tokens":                        {Class: RowSecurityNone},
	"applied_deliveries":                       {Class: RowSecurityNone},
	"block_index_event_cursors":                {Class: RowSecurityNone, Surface: "content"},
	"broker_revocations":                       {Class: RowSecurityNone},
	"browser_principals":                       {Class: RowSecurityNone},
	"ci_event_gaps":                            {Class: RowSecurityNone},
	"ci_event_held":                            {Class: RowSecurityNone},
	"ci_event_positions":                       {Class: RowSecurityNone},
	"ci_event_projections":                     {Class: RowSecurityNone},
	"ci_lane_controls":                         {Class: RowSecurityNone},
	"ci_loss_interior_scan":                    {Class: RowSecurityNone},
	"ci_loss_recovery":                         {Class: RowSecurityNone},
	"dashboard_assets":                         {Class: RowSecurityNone},
	"dashboard_build_assets":                   {Class: RowSecurityNone},
	"dashboard_builds":                         {Class: RowSecurityNone},
	"duty_holds":                               {Class: RowSecurityNone},
	"duty_passes":                              {Class: RowSecurityNone},
	"embedder_active":                          {Class: RowSecurityNone, Surface: "content"},
	"embeddings_rate_limit":                    {Class: RowSecurityNone, Surface: "content"},
	"embeddings_write_counts":                  {Class: RowSecurityNone, Surface: "content"},
	"event_horizon":                            {Class: RowSecurityNone, Surface: "content"},
	"github_connections":                       {Class: RowSecurityNone},
	"github_pending_links":                     {Class: RowSecurityNone},
	"github_rate_limits":                       {Class: RowSecurityNone},
	"graph_backfill_horizon":                   {Class: RowSecurityNone},
	"issue_facts_cursor":                       {Class: RowSecurityNone},
	"machine_login_revocations":                {Class: RowSecurityNone},
	"merge_bot_runner_event_failures":          {Class: RowSecurityNone},
	"merge_bot_runner_event_positions":         {Class: RowSecurityNone},
	"merge_window_event_stream":                {Class: RowSecurityNone},
	"merge_window_file_bootstrap_budget":       {Class: RowSecurityNone},
	"outbox_kept_expiry_cursor":                {Class: RowSecurityNone},
	"owner_lock_legacy_mark":                   {Class: RowSecurityNone},
	"parent_status_fix":                        {Class: RowSecurityNone},
	"people":                                   {Class: RowSecurityNone},
	"podview_metric_refreshes":                 {Class: RowSecurityNone},
	"release_pass_receipts":                    {Class: RowSecurityNone},
	"schema_migrations":                        {Class: RowSecurityNone},
	"search_text_versions_fill":                {Class: RowSecurityNone, Surface: "content"},
	"server_build_announcements":               {Class: RowSecurityNone},
	"server_process_excerpts_owed_by_document": {Class: RowSecurityNone},
	"server_process_keyword_spec_vectors":      {Class: RowSecurityNone, Surface: "content"},
	"server_process_mergeable_barriers":        {Class: RowSecurityNone},
	"server_process_rank_lock_order":           {Class: RowSecurityNone},
	"server_process_version_forms":             {Class: RowSecurityNone, Surface: "content"},
	"server_processes":                         {Class: RowSecurityNone},
	"session_projects_filled":                  {Class: RowSecurityNone, Surface: "content"},
	"suggestion_outcome_cursor":                {Class: RowSecurityNone, Surface: "content"},
	"text_tree_builds":                         {Class: RowSecurityNone, Surface: "content"},
	"user_sessions":                            {Class: RowSecurityNone},

	"ci_lane_serving":                    {Class: RowSecurityNone, View: true},
	"ci_receipt_uncovered":               {Class: RowSecurityServer, View: true},
	"ci_repair_needs":                    {Class: RowSecurityOwned, View: true},
	"graph_edges":                        {Class: RowSecurityLink, View: true},
	"merge_window_current_file_lists":    {Class: RowSecurityLink, View: true},
	"pull_request_serving_window_checks": {Class: RowSecurityLink, View: true},
}
