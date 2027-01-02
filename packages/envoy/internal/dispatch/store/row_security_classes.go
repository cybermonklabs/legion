package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

// RowSecurityClass says whose rows a relation of the database holds, and so which row security it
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
	// RowSecurityBeside is a relation whose row says something only about a row of another relation, which Beside names. It
	// holds no keys: a request reads the row exactly where it reads that other row, whose policy decides.
	RowSecurityBeside RowSecurityClass = "beside"
	// RowSecurityNone is a relation none of whose rows names or quotes a project's row.
	RowSecurityNone RowSecurityClass = "none"
	// RowSecurityOpen is a relation that nobody has judged yet. It gets no policy.
	RowSecurityOpen RowSecurityClass = "open"
)

// EveryProjectTarget and NobodyTarget are reserved targets, which no project's key can be (projects_key_check) and no
// viewer may name (Prepare). A row with the first is for a reader who sees every project, and the database adds it to the
// projects of an open viewer who does (dispatch_viewer_projects). Under the row policies, nobody reads a row with the
// second once anything is private.
const (
	EveryProjectTarget = "*"
	NobodyTarget       = "!"
)

// RowSecurityParent is a table a row takes its project from, and how the row names its row there.
//
// On is the SQL condition that joins the row, t, to its parent's row, p. An id that the row gives as text is compared
// in both types: a stamp finds the parent by an index on the column's own type, and a change of the parent finds the
// rows by an index on their text. A text of another form names no row and fails nothing.
//
// Second says the row takes the parent's second project in place of its project.
//
// Copy says this edge records the protection of copied words. Insert and replacement triggers
// stamp the source's key, and the backfill reads it for an unfilled row. The propagation never refreshes
// it when the source's key changes.
//
// Required is the SQL condition under which the row names a parent. A row whose parent nobody stores takes the
// NobodyTarget, among its targets where it has some and as its home where it has none, until the parent is stored.
//
// Late says that a row can be written before the parent's row, whose insert then passes its keys on.
// A session needs no such mark, because each row can name a session before it is recorded. A text can name an issue,
// a document, a component or a kind of lens that does not exist yet; the server draws the id of every other item.
//
// LateWhen is the SQL condition on the parent's row alone, p, that limits Late. An empty one limits nothing.
//
// An edge of Changes is joined the other way round: the changed row is t, and the row that takes its keys is p. There Late
// says that p can be written before t, and LateWhen is a condition on t.
//
// Lookup follows from On, and lets an index find the rows that a changed parent names. The propagation adds it, and no
// stamp does.
//
// Value is the SQL text over row t by which the row finds its parent, where nothing else joins the two and another
// transaction can be storing the parent. The stamp takes a shared lock on it before it looks, and the insert of the
// parent takes the lock alone, so the later of the two sees the row of the other. A row that names an issue, a document, a
// component or a project by its text takes the lock only where none is stored under that name.
//
// Awaited is the SQL condition over row t under which it copies one row of Table. While that row is missing, the words
// of its pull requests count as not read, so the edge is Late too.
type RowSecurityParent struct {
	Table    string
	On       string
	Second   bool
	Copy     bool
	Required string
	Late     bool
	LateWhen string
	Lookup   string
	Value    string
	Awaited  string
}

// RowSecurityTable is one relation's entry in RowSecurityClasses.
//
// Key names the column that holds a row's project where it is not project_key. The row's project
// is in subject_project where project_key has another meaning in the table, or where the earlier
// build reads another table's project_key by its bare name in a join with this one.
//
// OwnerKey names the column that holds the owner of a row of no project, where it is not owner, because the table has
// an owner of another kind.
//
// Parties names the column that holds the persons who may read a row of no project, where it is
// not parties.
//
// Parents are the rows that can give a row its project or its owner, in the order they are asked:
// the first that has one gives it. A table with a key and no parent states its project itself.
//
// Owner is the SQL that names the owner of a row, t, that no parent gives a project or an owner.
//
// Writer says that a row no parent places takes the project of the credential that wrote it last. A change of a
// column that this placement is read from counts as such a write.
// Going requests and runs trust retained writer_decides. If the writer and parent have the same
// project, a wrong true flag passes key equality and completeness; writer_origin still differs
// after a viewerless restamp. These checks do not prove which source supplied the original placement.
//
// WriterWhen is the SQL condition over row t under which the writer places the row and Owner owns it. Every other row has a
// parent. The two kinds of row have a stamp each (stampsByWriterSQL).
//
// WriterFactsFrom names the table whose row of the same id, where one is stored, says who wrote this one: Dispatch makes
// the row from that one, and then no credential of the writer is at hand.
//
// Answered is the row whose persons a row of no project has beside its own, while that row has no project either: whoever
// asked reads the answer.
//
// ErrorAuthorFrom names the table whose attempt of the same post says who wrote an error that has no author here.
//
// KeysOfParent says that a row names one row and nothing else, so its stamp copies every key of that row.
//
// Targets are the rows that can give a link its second project, asked as Parents are. A link that
// names no project's row holds the empty string there.
//
// Placed says who gives a row its project where the entry names no parent and no owner.
//
// HomeOnly says why a row leaves out the second projects of a parent that has them.
//
// Unfound says why a row that names an item cannot miss it, or why it may then fall to its owner, where the entry
// has an owner as its last resort.
//
// EachTarget says that a link holds the project of every row that Targets reaches, in
// target_project_keys, and not of the first, in target_project_key. A project that a row holds
// there stays, so a writer can add one that no other row gives.
//
// EveryProjectWhen is an optional SQL Boolean expression over row t that adds EveryProjectTarget when true. It is for a
// row whose source is not found and that is only a link. A marker does not replace known project targets.
//
// NobodyWhen adds NobodyTarget in the same way. It is for a row that holds words of an item that is not found: they can
// be from a message between other people. Once the item is there, the marker is a wrong key.
//
// ClosedUnplaced says that a row which nobody can place takes the NobodyTarget, where a row of another table stays without
// second projects: one that copies a closed row, and one of a run that noted no sources.
//
// EveryProjectStops says why a table that takes targets from this one need not hold a '*' of it above a source that is
// not filled. Such a table then keeps the stamp that it has without the marker.
//
// SourceRule says that a row stores source_rule_required and words_unread: whether the source rule of its repository
// protects it, which it does unless the own words of every pull request of the row name an issue, and whether some of
// those words are not read. A table takes both from the pull requests that its Targets reach.
//
// SourceRuleWhen and WordsUnreadWhen are both as SQL Booleans over row t of a table that holds the pull requests
// themselves. A null is a row whose claims are not settled yet.
//
// PullRequests is the SQL of a jsonb array of the pull request numbers that row t names. No edge shows a number of no
// stored pull request: its words are not read, and it keeps the source rule required. The stamp takes the lock of such
// a number before it looks, so the first item of the pull request reaches the row.
//
// Commits is an SQL query over row t of the commits by which rows find it. The stamp of a new row, or of one that
// names other commits, takes the lock on each commit alone, as a new commit of a pull request does. So it waits for each row that
// looked for the commit, and passes its keys on to it.
//
// SourceRuleFor is the SQL condition over row t under which a row of a table with a home of its own copies a row about a
// repository. Its home and the source rule then both decide who reads it, and it keeps its last targets and source rule
// once no row that it copies stands. Every other row of the table holds no source rule.
//
// Repository is the SQL over row t of the repository whose source rule it takes, where that is not t.repo.
//
// EveryProjectReader writes into the table's own rule that a full member who sees every project reads a row with
// EveryProjectTarget. Nearly no row needs it, because the projects of such a viewer hold that mark (dispatch_viewer_projects):
// only one that also names what is no project, as NobodyTarget is, has no other reader.
//
// Beside is the row that a row of a RowSecurityBeside relation is about, and KeylessReason says why the relation stores
// no keys, as others about that row do.
//
// Holds says what a row of the server's own work names or quotes.
//
// Requests says that a request reads or writes a relation of the server's own work, by name,
// through a view or through a trigger. Where no policy judges such a relation, its rows hold keys and states and no words
// of an item. One that holds words of an item needs ClosedLater as well.
//
// ClosedLater says why a relation stands open to requests that no request may use in the end, or whose rows a policy has to
// judge. Row security cannot be turned on while RequestRole has a right on it and no policy judges its rows. rowSecurityClosedLater holds these texts.
//
// Owes says that any row is an unfinished repair of stored keys.
//
// PartitionOf names the partitioned table this one is a partition of, whose class it has.
//
// Retirable marks a partition that normal retention (DropTextTreePartitionsBelow) can detach and
// drop after migration while its partitioned parent remains; it must still be inspected whenever present.
//
// View says that the relation is a view, which has the class of the rows it shows.
//
// Unkeyed says that no migration has added the columns of the table's class yet.
//
// TargetOnly keeps an Unkeyed relation's target columns current without deriving a source home for it or from it.
// A table with a SourceRule takes a request policy from them, a server index keeps its deny-all policy, and any
// other table takes none.
//
// Source keeps stored source protection on a server index without exposing its rows directly.
//
// WriterActor is the recorded actor expression used when a writer has no request settings.
//
// Recipient is a person or session address whose eligible project and person are stamped when the row is written or
// the address changes. A session's count only where that write's viewer may read it.
//
// Changes names reverse dependencies refreshed after an insert or replacement of this row. The insert of a NarrowInsert
// table refreshes only the Late ones.
//
// CustomKeyColumns are the stored keys of a specialized policy and stamper.
//
// CopyChanges names source-pointer columns whose replacement restamps copied protection.
//
// Surface identifies the work surface that owns the relation; it does not decide access.
//
// Activated says the surface's migration installs this relation's row-security contract.
//
// FixedKeys says why no write, request or background, changes a row's keys after its first ones. Such a row passes
// its keys on at its insert alone, along the edges that are Late, and a stamp takes no lock that only orders it with
// a change of those keys.
//
// FillRowLimit is how long a key fill's transaction may take for one row that ran out of the usual time, and zero gives
// the row no more. A save waits for the row that long, and the server looks for a deadlock once it has waited
// deadlock_timeout. A fill that then asks for one more lock can have the save cancelled, so only a table whose fill
// writes no other table has a limit here.
//
// StoredAgain says that a writer deletes rows of the table and stores them again before it asks for its owner locks. The
// insert then passes keys on only to a row that holds others: a writer who holds the owner lock can hold the rest.
//
// LeavesUnfilled keeps an insert from stamping a row without keys whose table's fill has not started. That fill reaches
// the row, since it waits for every transaction that wrote before it started. It cannot see one that has only read, so a
// repeatable read writer could miss the start, and none may insert into a table with this field. An update leaves such a
// row to the fill as well (leftToFill).
//
// UpdatesLeaveUnfilled keeps an update from stamping a row without keys while the table's fill has not begun, for a table
// of which one write of the server changes many rows. A change of a column that the stamp reads stamps the row even then.
// The fill reaches the row as it does under LeavesUnfilled, so no repeatable read writer may update such a table. From the
// fill's beginning on each update stamps the row, because it can bring the row to a page that the fill has passed.
//
// Upserted is the primary key, and the only unique key, of a table whose stored rows the server writes with an insert
// that turns into an update. PostgreSQL stamps the new row before it finds the stored one, so the stamp takes the keys
// of the stored row (storedKeysSQL), which it holds for key share. No writer of such a table may write a row and ask for
// it for update afterwards: it would wait for an insert that waits for it.
//
// JudgedTriggers names each trigger, not one of the row security, that runs before an update of the keys alone, with the
// reason why it changes no other column. A propagation compares the rows that such a trigger saw.
//
// GenericPlanStamp has the stamp's first file set plan_cache_mode = force_generic_plan. onePlanFunctions gives it to the
// stamps that got it later.
//
// PlainStamp gives the stamp of a link its short way (hasPlainStamp).
//
// OneArtifactSearch keeps one condition in the stamp for an artifact's address and its id, which eachSearch splits.
//
// PlainWhen is a condition on a row p of the table without which a stamp judges the row that names it the full way.
//
// GenericPlanPropagation is GenericPlanStamp for the propagation.
//
// NarrowInsert says that an insert passes keys on along its Late edges alone, those of Changes among them, by a trigger of
// its own. Without it, an insert passes them on along every edge of Changes.
//
// KeyOrder is the order in which one write takes several rows of the table. It ends with the primary key, in the
// key's own order. A column before the key is never null and never changes, and KeyOrderReason says why it is there.
// A propagation locks rows that pass their keys on in this order before it writes them: the locks that the rows' own
// triggers take come after the whole statement, too late to keep two writes in one order.
//
// OrdersRestamp says that a statement of the server locks several of the rows that take their keys from one row. A
// propagation then locks them in KeyOrder too, although they pass no keys on. statementOrders, beside the store's tests,
// lists the orders of those statements, and nothing compares it with them.
//
// MeetsInOneRow says why a propagation may write rows of the table in no order although a statement of the server locks
// several of them in one: the two have at most one row in common, one of them keeps the other from running beside it, or
// a deadlock between them is accepted, and the reason says what its loser gets.
//
// GeneratorMarks is what only the generator of the migrations reads, so a build with no tag holds nothing in it.
//
// LockOrder is the table's place in the order in which one write takes the rows of several tables. The tables without
// one come after the rest, by name. The outbox's record alone takes graph_nodes before events: one call locks both the
// sessions and the nodes that its graph write names, and a use of a session holds the session while it writes the events
// that mark its agent.
type RowSecurityTable struct {
	GeneratorMarks

	Class                           RowSecurityClass
	Key                             string
	OwnerKey                        string
	Parties                         string
	Parents                         []RowSecurityParent
	Owner                           string
	Writer                          bool
	WriterWhen                      string
	WriterFactsFrom                 string
	Answered                        RowSecurityParent
	ErrorAuthorFrom                 string
	KeysOfParent                    bool
	Targets                         []RowSecurityParent
	Placed                          string
	HomeOnly                        string
	Unfound                         string
	EachTarget                      bool
	EveryProjectWhen                string
	NobodyWhen                      string
	ClosedUnplaced                  bool
	EveryProjectStops               string
	SourceRule                      bool
	SourceRuleWhen, WordsUnreadWhen string
	PullRequests                    string
	Commits                         string
	SourceRuleFor                   string
	Repository                      string
	EveryProjectReader              bool
	Beside                          RowSecurityParent
	KeylessReason                   string
	Holds                           string
	Requests                        bool
	ClosedLater                     string
	Owes                            bool
	PartitionOf                     string
	Retirable                       bool
	View                            bool
	Unkeyed                         bool
	TargetOnly                      bool
	Source                          bool
	WriterActor                     string
	Recipient                       string
	Changes                         []RowSecurityParent
	FillRowLimit                    time.Duration
	CustomKeyColumns                []RowSecurityColumn
	CopyChanges                     []string
	Surface                         string
	Activated                       bool
	sessionTuplesBefore             bool
	FixedKeys                       string
	StoredAgain                     bool
	LeavesUnfilled                  bool
	UpdatesLeaveUnfilled            bool
	Upserted                        []string
	JudgedTriggers                  map[string]string
	GenericPlanStamp                bool
	PlainStamp                      bool
	reachesUnseen                   bool
	OneArtifactSearch               bool
	PlainWhen                       string
	GenericPlanPropagation          bool
	NarrowInsert                    bool
	KeyOrder                        []string
	KeyOrderReason                  string
	OrdersRestamp                   bool
	MeetsInOneRow                   string
	LockOrder                       int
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
	return t.Class == RowSecurityLink || t.Source || t.EachTarget || len(t.Targets) != 0 || t.EveryProjectWhen != "" || t.NobodyWhen != ""
}

func (t *RowSecurityTable) giveTargets(name string, targets []RowSecurityParent) {
	if len(t.Targets) != 0 {
		panic("row security: the class of " + name + " has targets already, and this step would drop them")
	}
	t.Targets = targets
}

// KeyColumn is the column that holds the project of a row of the table.
func (t RowSecurityTable) KeyColumn() string {
	if t.Key != "" {
		return t.Key
	}
	return "project_key"
}

// OwnerColumn is the column that holds the owner of a row of the table that is no project's.
func (t RowSecurityTable) OwnerColumn() string {
	if t.OwnerKey != "" {
		return t.OwnerKey
	}
	return "owner"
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

func (t RowSecurityTable) installed() bool {
	return t.Keyed() && !t.View && t.PartitionOf == "" && (t.TargetOnly || !t.Unkeyed && (t.Surface == "" || t.Activated))
}

func (t RowSecurityTable) edges() []RowSecurityParent {
	if t.TargetOnly {
		return slices.Clone(t.Targets)
	}
	return slices.Concat(t.Parents, t.Targets)
}

// RowSecurityList is the class of each relation, by its name.
type RowSecurityList map[string]RowSecurityTable

func (l RowSecurityList) gives(edge RowSecurityParent) bool {
	above := l[edge.Table]
	return !above.Unkeyed || above.TargetOnly && edge.Second
}

// HoldsOwner says whether a row of the table can be no project's and have an owner in its place.
func (l RowSecurityList) HoldsOwner(name string) bool {
	return l.holdsOwner(name, nil)
}

type ownerPath struct {
	name string
	from *ownerPath
}

func (l RowSecurityList) holdsOwner(name string, from *ownerPath) bool {
	for path := from; path != nil; path = path.from {
		if path.name == name {
			return false
		}
	}
	table := l[name]
	if table.Source {
		return true
	}
	if table.Class != RowSecurityLink {
		return table.Class == RowSecurityOwned
	}
	path := ownerPath{name: name, from: from}
	return table.Owner != "" || slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool {
		return l.holdsOwner(parent.Table, &path)
	})
}

// KeyColumns are the columns that hold what a row of the table belongs to, by its class: its
// project; then its owner and the persons who may read it, where it can be no project's; then its
// second project, where it is a link; then what its source rule reads. A TargetOnly table holds no project or owner.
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
			columns = append(columns, table.OwnerColumn(), table.PartiesColumn())
		}
	}
	if table.HasTargets() {
		columns = append(columns, table.TargetColumn())
		columns = append(columns, "target_owner_required", "target_parties")
	}
	if table.SourceRule {
		columns = append(columns, "source_rule_required", "words_unread")
	}
	return columns
}

type from = []RowSecurityParent

func rowOf(table, on string) RowSecurityParent { return RowSecurityParent{Table: table, On: on} }

func uuidNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = " + uuidOf(text)
}

func uuidOf(text string) string {
	return "(case when (" + text + ") ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (" + text + ")::uuid end)"
}

func numberNamed(column, text string) string {
	return "p." + column + "::text = " + text + " and p." + column + " = (case when (" + text + ") ~ '^-?[0-9]{1,18}$' then (" + text + ")::bigint end)"
}

func lateRowOf(table, on string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Late: true}
}

var claimedIssue = RowSecurityParent{Table: "issues", On: "p.key = t.body_issue_key", Late: true, Lookup: "t.body_issue_key <> ''", Value: "t.body_issue_key"}

func requiredRowOf(table, on, required string) RowSecurityParent {
	return RowSecurityParent{Table: table, On: on, Required: required}
}

func lateOf(edge RowSecurityParent) RowSecurityParent {
	edge.Late = true
	return edge
}

func lateIssueOf(column string) RowSecurityParent {
	edge := lateOf(issueOf(column))
	edge.Value = "t." + column
	return edge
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

func postDocumentOf(column string) RowSecurityParent {
	return rowOf("artifacts", "p.id = t."+column)
}

func askOf(column string) RowSecurityParent {
	return requiredRowOf("asks", "p.id = t."+column, "t."+column+" is not null")
}

const undeliveredNotice = `t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-outbox'`

const askedForRewrite = `t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer'`

var rewrittenAsk = requiredRowOf("asks", askedForRewrite+
	` and p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid`, askedForRewrite)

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
	requiredRowOf("comments", "t.post_kind = 'comment' and p.id = t.post_id", "t.post_kind = 'comment'"),
	requiredRowOf("messages", "t.post_kind in ('message', 'broadcast') and p.id = t.post_id", "t.post_kind in ('message', 'broadcast')"),
}

var wordQuestionSources = from{
	rowOf("definitions", `t.source = 'define' and 'define:' || p.id::text = t.text_key and p.id = `+uuidOf("substr(t.text_key, 8)")),
	rowOf("events", `t.source = 'event' and p.id = t.event_id`),
	rowOf("projects", `p.key = t.project`),
}

func windowOwnerOf(column string) from {
	item := fmt.Sprintf("split_part(split_part(t.%s, '#', 1), '/', 2)", column)
	return from{
		rowOf("issues", "t.kind = 'issue' and p.key = t."+column),
		rowOf("artifacts", fmt.Sprintf("t.kind = 'document_block' and p.id::text = split_part(t.%s, '#', 1)", column)),
		rowOf("comments", "t.kind = 'comment_block' and p.id::text = "+item),
		rowOf("messages", "t.kind = 'message_block' and p.id::text = "+item),
		lateRowOf("asks", "t.kind = 'ask_part' and p.id::text = "+item),
	}
}

type lateItems struct {
	tables []string
	blocks bool
	nodes  string
}

func itemRowsOf(kind, id string, late lateItems) from {
	edge := func(table, on string, isLate bool) RowSecurityParent {
		return RowSecurityParent{Table: table, On: on, Late: isLate && slices.Contains(late.tables, table)}
	}
	item := func(table, on string) RowSecurityParent { return edge(table, on, true) }
	holder := func(table, on string) RowSecurityParent { return edge(table, on, late.blocks) }
	block := fmt.Sprintf("t.%s in ('block', 'comment_block', 'ask_block', 'message_block')", kind)
	named := func(edge RowSecurityParent, when, value string) RowSecurityParent {
		if edge.Late {
			edge.Value = "case when " + when + " then " + value + " end"
		}
		return edge
	}
	isIssue, isDocument, isComponent := fmt.Sprintf("t.%s = 'issue'", kind), fmt.Sprintf("t.%s in ('artifact', 'document')", kind), fmt.Sprintf("t.%s = 'component'", kind)
	documentOfBlock := fmt.Sprintf("split_part(t.%s, '#', 1)", id)
	postOfBlock := func(post string) string {
		return fmt.Sprintf("%s and t.%s like '%s/%%' and p.id::text = split_part(split_part(t.%[2]s, '#', 1), '/', 2)", block, id, post)
	}
	return from{
		named(item("issues", isIssue+" and p.key = t."+id), isIssue, "t."+id),
		named(item("artifacts", fmt.Sprintf("%s and (p.ref_key = t.%[2]s or p.id::text = t.%[2]s)", isDocument, id)), isDocument, "t."+id),
		named(holder("artifacts", block+" and p.ref_key = "+documentOfBlock), block, documentOfBlock),
		item("comments", fmt.Sprintf("t.%s = 'comment' and p.id::text = t.%s", kind, id)),
		holder("comments", postOfBlock("comment")),
		item("asks", fmt.Sprintf("t.%s = 'ask' and p.id::text = t.%s", kind, id)),
		holder("asks", postOfBlock("ask")),
		item("messages", fmt.Sprintf("t.%s = 'message' and p.id::text = t.%s", kind, id)),
		holder("messages", postOfBlock("message")),
		item("check_results", fmt.Sprintf("t.%s = 'result' and p.id::text = t.%s", kind, id)),
		named(item("components", isComponent+" and p.project_key || '/' || p.id = t."+id), isComponent, "t."+id),
		item("handoffs", fmt.Sprintf("t.%s = 'handoff' and ", kind)+uuidNamed("id", "t."+id)),
		item("projects", fmt.Sprintf("t.%s = 'project' and p.key = t.%s", kind, id)),
		item("agent_sessions", fmt.Sprintf("t.%s = 'session' and p.id = t.%s", kind, id)),
	}
}

func itemNamed(kind, id string) from { return itemNamedAfter(kind, id, lateItems{}) }

func itemLinked(kind, id string) from {
	return withSecondProjects(itemNamedAfter(kind, id, lateItems{tables: []string{"issues", "artifacts", "components"}, blocks: true, nodes: "p.kind = 'lens_kind'"}))
}

func withSecondProjects(edges from) from { return slices.Concat(edges, secondProjectsOf(edges)) }

var personLinkKinds = []string{"alias_of", "answered_by", "authored_by", "decided_by", "kept_by", "removed_by"}

func personLinkSQL(kind, toKind string) string {
	return fmt.Sprintf("%s = 'person' and %s in (%s)", toKind, kind, QuoteLiterals(personLinkKinds))
}

func personLinked() from {
	return nodesWhen("not ("+personLinkSQL("t.kind", "t.to_kind")+")", itemLinked("to_kind", "to_id"))
}

func relationLinked() from { return nodesWhen("t.to_kind <> 'value'", personLinked()) }

func nodesWhen(condition string, edges from) from {
	for index := range edges {
		if edges[index].Table == "graph_nodes" {
			edges[index].On = condition + " and " + edges[index].On
		}
	}
	return edges
}

func itemNamedAfter(kind, id string, late lateItems) from {
	node := rowOf("graph_nodes", fmt.Sprintf("p.kind = case t.%[1]s when 'lens_block' then 'block' else t.%[1]s end and p.id = t.%[2]s", kind, id))
	node.Late, node.LateWhen = late.nodes != "", late.nodes
	return append(itemRowsOf(kind, id, late), node)
}

var roleProjects, namedRoleProjects = func() (from, RowSecurityParent) {
	var own from
	keys := RoleProjectKeysSQL("t.id")
	named := func(on, value string) RowSecurityParent {
		edge := lateRowOf("projects", "t.kind = 'role' and p.key "+on)
		edge.Lookup = `strpos(upper(t.id collate "C"), p.key) > 0`
		edge.Value = value
		return edge
	}
	for _, key := range keys {
		own = append(own, named("= "+key, "case when t.kind = 'role' then "+key+" end"))
	}
	return own, named("in ("+strings.Join(keys[:], ", ")+")", "")
}()

var nodeItemOf = slices.Concat(itemRowsOf("kind", "id", lateItems{tables: []string{"issues", "artifacts", "comments", "asks", "messages"}}),
	from{RowSecurityParent{Table: "projects", On: "p.key = t.project_key", Late: true, Value: "t.project_key"}}, roleProjects,
	from{rowOf("projects", "t.kind = 'artifact' and p.key = substring(t.id from '^("+keyshape.ProjectKeyShape+")(?:-[0-9]+)?/')")},
)

const carriedPass = `t.carried_from is not null and p.check_artifact_id = t.check_artifact_id and p.check_block_id = t.check_block_id` +
	` and p.commit_sha = t.carried_from and p.verdict = 'pass'` +
	` and coalesce(p.event_seq < t.event_seq, (p.created_at, p.id) < (t.created_at, t.id))`

const deploymentOwned = `'deployment'`

const heldByForeignKey = "a foreign key holds the item that it names"

const ownSessionMark = "it is the person's own mark on a session, and it stays theirs when they no longer see the session"

func noneOf(edges from) string {
	found := make([]string, len(edges))
	for i, edge := range edges {
		found[i] = "exists (select from public." + edge.Table + " p where " + edge.On + ")"
	}
	return "not (" + strings.Join(found, " or ") + ")"
}

const (
	tupleIsLink = `t.to_kind in ('artifact', 'ask', 'ask_block', 'block', 'check', 'comment', 'comment_block', 'component', 'constraint', 'interaction', 'issue', 'lens',
		'lens_block', 'lens_kind', 'message', 'message_block', 'page', 'person', 'requirement', 'result', 'risk', 'role', 'session')`
	priorityTupleIsLink = `t.to_kind in ('issue', 'priority')`
	referenceIsLink     = `t.from_kind in ('ask', 'comment', 'message')`
)

var (
	tupleLostSource = unknownSource +
		noneOf(from{rowOf("graph_nodes", "p.kind = t.from_kind and p.id = t.from_id")})
	priorityTupleLostSource = noneOf(from{rowOf("issues", "t.from_kind = 'issue' and p.key = t.from_id"), rowOf("priority_nodes", "p.kind = t.from_kind and p.id = t.from_id")})
	referenceLostSource     = noneOf(itemNamed("from_kind", "from_id"))
)

const projectsOwn = "its writer: the row is the project's own and copies no item"

const issuesProject = "its writer: the project of the issue, which no change moves"

func actorOwner(column string) string { return ownerNamed("t." + column) }

func ownerNamed(actor string) string {
	return fmt.Sprintf(`case %[1]s ->> 'kind' when 'session' then coalesce('session:' || nullif(%[1]s ->> 'id', ''), 'person:' || nullif(%[1]s ->> 'owner', ''), 'session:' || (%[1]s ->> 'id')) when 'user' then 'person:' || (%[1]s ->> 'id') else 'deployment' end`, actor)
}

const tupleWriter = `coalesce(t.who, (select caused.actor from events caused where caused.id = t.source_event), '{}')`

var tupleOwner = `(select ` + ownerNamed("writer.who") + ` from (select ` + tupleWriter + ` as who) writer)`

var nodeOwner = `case when t.kind = 'session' then 'session:' || t.id when t.kind = 'person' then 'person:' || t.id when t.kind in ('attribute', 'supertag', 'lens_kind', 'role', 'page') then 'deployment' else ` + actorOwner("made_by") + ` end`

var knownWithoutNode = map[string]string{
	"attribute": deploymentsNode,
	"lens_kind": deploymentsNode,
	"page":      deploymentsNode,
	"person":    "a person belongs to no project",
	"role":      deploymentsNode,
	"session":   "no code removes a session, so one that is missing has never used Dispatch",
	"supertag":  deploymentsNode,
}

const deploymentsNode = "its node is the deployment's, whoever writes it"

var unknownSource = fmt.Sprintf("(t.from_kind not in (%s) or t.from_kind = 'session' and octet_length(t.from_id) > %d) and ",
	quotedList(slices.Sorted(maps.Keys(knownWithoutNode))), MaxSessionIDBytes)

func quotedList(values []string) string { return "'" + strings.Join(values, "', '") + "'" }

// RowSecurityClasses is the class of every table, partition and view of the database, and where
// each table's rows take their project from. FillKeys and the triggers are made from it.
// TestEveryTableIsClassedForRowSecurity compares it with the catalog of a migrated database, so a
// migration that makes a relation adds its entry here.
//
// One rule stands behind every entry: a row is finished only when every source that it names is known, and else it waits
// without keys, since nobody looks at a finished row again. Where a source can stay missing for good, the entry says what
// the row is then (Unfound, NobodyWhen, EveryProjectWhen).
//
// For the tables of content an entry here is not the whole rule: init in row_security_content.go changes the class, the
// parents and the targets of some of them. Read both before you rely on an entry.
var RowSecurityClasses = RowSecurityList{
	"architecture_snapshots":       {Class: RowSecurityProject, Placed: projectsOwn},
	"architecture_sources":         {Class: RowSecurityProject, Placed: projectsOwn},
	"check_ins":                    {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "content", Activated: true},
	"check_state_serials":          {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"check_state_sets":             {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{documentOf("check_artifact_id")}},
	"check_states":                 {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{documentOf("check_artifact_id")}},
	"component_depends":            {Class: RowSecurityProject, Placed: projectsOwn},
	"component_facts":              {Class: RowSecurityProject, Placed: projectsOwn},
	"components":                   {Class: RowSecurityProject, Placed: projectsOwn, FixedKeys: "an import deletes a component and stores it again, a foreign key holds its project to its source's, and searchlabel refuses code that updates it", StoredAgain: true, KeyOrder: []string{"project_key", "id"}, LockOrder: 700},
	"core_outage_effects":          {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"core_outage_items":            {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"design_gate_changes":          {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"design_gate_publications":     {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"design_gates":                 {Class: RowSecurityProject, Parents: from{issueOf("issue")}, Unkeyed: true},
	"embedding_issue_sources":      {Class: RowSecurityProject, Parents: from{issueOf("key")}, Unkeyed: true},
	"event_write_ids":              {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"file_text":                    {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}},
	"handoffs":                     {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 800},
	"issue_component_members":      {Class: RowSecurityProject, Placed: projectsOwn},
	"issue_components":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"issue_external_links":         {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_facts":                  {Class: RowSecurityLink, NobodyWhen: namesNoIssue("root_key"), Placed: issuesProject, Targets: from{lateIssueOf("issue_key"), rowOf("issues", "p.key = nullif(t.root_key, '')")}, EachTarget: true, Surface: "content"},
	"issue_filings":                {Class: RowSecurityLink, NobodyWhen: namesNoIssue("filer_issue") + " or " + namesNoIssue("root_key"), Placed: issuesProject, Targets: from{lateIssueOf("issue_key"), rowOf("issues", "p.key = nullif(t.filer_issue, '')"), rowOf("issues", "p.key = nullif(t.root_key, '')")}, EachTarget: true, Surface: "content"},
	"issue_folds":                  {Class: RowSecurityProject, Placed: issuesProject, Surface: "relationships", Activated: true},
	"issue_last_event":             {Class: RowSecurityProject, Placed: issuesProject, Surface: "relationships", Activated: true},
	"issue_resolved":               {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, GenericPlanStamp: true},
	"issue_role_holder_revisions":  {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_role_holders":           {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_role_session_holders":   {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issue_sessions":               {Class: RowSecurityProject, Parents: from{lateIssueOf("issue_key")}, Unkeyed: true},
	"issue_task_progress_rules":    {Class: RowSecurityProject, Parents: from{lateIssueOf("issue_key")}, Unkeyed: true, Surface: "content"},
	"issues":                       {Class: RowSecurityProject, Placed: "the issue itself, whose key names the project", Surface: "issues", FixedKeys: "the project is part of the issue's key, is there from the insert, and the trigger issues_key_has_project_prefix refuses another one", JudgedTriggers: map[string]string{"issues_key_has_project_prefix": "it returns the row as it is, or refuses the update"}, KeyOrder: []string{"key"}, LockOrder: 40},
	"issues_never_appended":        {Class: RowSecurityProject, Parents: from{issueOf("key")}, Surface: "relationships", Activated: true},
	"legion_current":               {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"legion_event_cursors":         {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"legion_event_parts":           {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"legion_fences":                {Class: RowSecurityProject, Placed: projectsOwn},
	"legion_observations":          {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"legion_reads":                 {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"legion_settings":              {Class: RowSecurityProject, Placed: projectsOwn, Key: "project"},
	"near_copy_checks":             {Class: RowSecurityProject, Placed: "its writer: the project that the issue or the question was to be made in. The candidates of an issue are issues of that project alone. A question can name, by their ids alone, questions on the parent of its issue, which can stand in another project"},
	"priority_members":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, GenericPlanStamp: true},
	"project_access":               {Class: RowSecurityProject, Placed: projectsOwn},
	"project_access_changes":       {Class: RowSecurityProject, Parents: from{rowOf("events", `p.id = t.event_id`)}, HomeOnly: "an event that changes access names no other row", Unkeyed: true},
	"project_controllers":          {Class: RowSecurityProject, Placed: projectsOwn},
	"project_privacy_acks":         {Class: RowSecurityProject, Placed: projectsOwn},
	"project_privacy_preparations": {Class: RowSecurityProject, Placed: projectsOwn},
	"project_rank_orders":          {Class: RowSecurityProject, Placed: projectsOwn},
	"project_role_holder_marks":    {Class: RowSecurityProject, Placed: projectsOwn},
	"projects":                     {Class: RowSecurityProject, Placed: projectsOwn, Key: "key", FixedKeys: "the key is the row's own name, is there from the insert, and a foreign key refuses an update of it once an issue names the project", KeyOrder: []string{"key"}, LockOrder: 20},
	"question_project_revisions":   {Class: RowSecurityProject, Placed: projectsOwn},
	"related_checks":               {Class: RowSecurityProject, Placed: "its writer: the project of the text that was checked"},
	"repo_projects":                {Class: RowSecurityProject, Placed: projectsOwn, Key: "project", KeyOrder: []string{"repo"}, LockOrder: 2200},
	"search_coverage_issues":       {Class: RowSecurityProject, Parents: from{issueOf("key")}, Unkeyed: true},
	"search_text_versions_spec":    {Class: RowSecurityProject, Parents: from{lateOf(requiredRowOf("search_text_versions", "p.kind = 'issue' and p.id = t.id and p.event_seq = t.event_seq", "true"))}, HomeOnly: "it keeps issues alone, which have no second projects", Unkeyed: true},
	"spec_check_results":           {Class: RowSecurityProject, Placed: projectsOwn},
	"spec_check_run_reads":         {Class: RowSecurityProject, Placed: projectsOwn},
	"spec_sources":                 {Class: RowSecurityProject, Placed: projectsOwn},
	"user_issue_state":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Unkeyed: true},
	"user_threads":                 {Class: RowSecurityProject, MeetsInOneRow: "the statement takes one person's threads, and a post gives its keys to one row of each person"},
	"workflow_run_launch_seals":    {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true},
	"workflow_run_launches":        {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true},
	"workflow_run_reports":         {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "relationships", Activated: true, KeyOrder: []string{"id"}, LockOrder: 850},

	"answer_agreements":              {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"artifact_deletions":             {Class: RowSecurityOwned, Key: "subject_project", Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_retirements":           {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_reviews":               {Class: RowSecurityOwned, Unfound: heldByForeignKey, Parents: from{projectDocumentOf("artifact_id")}, Owner: actorOwner("actor"), Writer: true, WriterActor: "t.actor"},
	"artifact_version_counts":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"artifact_version_forms":         {Class: RowSecurityOwned, Parents: from{lateOf(requiredRowOf("artifact_versions", `p.id = t.version_id`, "true"))}, Unkeyed: true, MeetsInOneRow: "a deadlock with the fill of the task run starts is accepted: the loser's whole transaction rolls back, the fill runs its batch again, and a document's move that lost can be sent again"},
	"artifact_versions":              {Class: RowSecurityOwned, Unfound: heldByForeignKey, Parents: from{projectDocumentOf("artifact_id")}, Owner: `(select 'session:' || file.session_id from public.artifacts file where file.id = t.artifact_id)`, Writer: true, WriterActor: "t.authors -> -1", KeyOrder: []string{"id"}, LockOrder: 200},
	"artifacts":                      {Class: RowSecurityOwned, NarrowInsert: true, Unfound: "its versions are its own, and a foreign key holds its project", Key: "subject_project", Parents: from{rowOf("projects", `p.key = t.project_key`), lateRowOf("artifact_versions", `t.project_key is null and p.artifact_id = t.id and p.number = (select max(newest.number) from public.artifact_versions newest where newest.artifact_id = t.id)`)}, Owner: `'session:' || t.session_id`, Writer: true, WriterActor: "t.created_by", KeyOrder: []string{"id"}, LockOrder: 300},
	"ask_block_state":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_block_texts":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_blocks":                     {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"ask_followers":                  {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true, KeyOrder: []string{"ask_id", "session_id"}, OrdersRestamp: true},
	"ask_rewrites":                   {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"asks":                           {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), postDocumentOf("artifact_id")}, KeyOrder: []string{"id"}, LockOrder: 400},
	"branch_commits":                 {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"ci_check_map_heads":             {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"ci_check_maps":                  {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"ci_check_runs":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_check_suites":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_commit_statuses":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_workflow_jobs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"ci_workflow_runs":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf}, EachTarget: true, Unkeyed: true, TargetOnly: true, Upserted: []string{"run_id", "run_attempt"}},
	"comment_block_state":            {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_block_texts":            {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_blocks":                 {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_fallback_copies":        {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_list_marks":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, JudgedTriggers: map[string]string{"comment_list_marks_guard": "it returns the row as it is, or refuses the update"}, Unkeyed: true},
	"comment_mentions":               {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_thread_follows":         {Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Unkeyed: true},
	"comment_watermarks":             {Class: RowSecurityProject, Parents: from{issueOf("issue_key"), documentOf("artifact_id")}, JudgedTriggers: map[string]string{"comment_watermarks_guard": "it returns the row as it is, or refuses the update"}, Unkeyed: true},
	"commit_holds":                   {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"commit_pull_reads":              {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
	"decision_keeps":                 {Class: RowSecurityOwned, Unfound: heldByForeignKey, Parents: from{projectDocumentOf("artifact_id")}, Owner: `'person:' || t.kept_by`, Writer: true, Unkeyed: true},
	"definitions":                    {Class: RowSecurityLink, EachTarget: true, Unfound: heldByForeignKey, Key: "subject_project", Parents: from{askOf("ask_id"), projectDocumentOf("artifact_id")}, Owner: `'person:' || t.person`, Writer: true, WriterActor: "jsonb_build_object('kind', 'user', 'id', t.person)", KeyOrder: []string{"id"}, LockOrder: 1000},
	"delivery_changes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_pull_requests", `t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and `+numberNamed("number", "t.ref"))), secondProjectOf(rowOf("delivery_runs", `t.kind in ('run', 'run_job') and lower(p.repo) = lower(t.repo) and `+numberNamed("run_id", "t.ref"))), rowOf("issues", `t.kind in ('issue_facts', 'issue_filings') and p.key = t.ref`), rowOf("projects", `t.kind in ('issue_facts', 'issue_filings') and p.key = t.repo`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_session_group_members": {Class: RowSecurityServer, Holds: "a session of any project and the group that holds it", Requests: true},
	"deploys":                        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `t.source = 'delivery_run' and lower(p.repo) = lower(t.repo) and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"doc_ask_block_authors":          {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_checkpoints":                {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"doc_closed_edit_sources":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_conditional_edit_queue":     {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_guarded_ranges":             {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_pending_authors":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_refused_clients":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_retired_clients":            {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_room_state":                 {Class: RowSecurityOwned, OwnerKey: "owner_key", Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"doc_snapshots":                  {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"doc_updates":                    {Class: RowSecurityOwned, Parents: from{copiedRowOf(documentOf("artifact_id"))}, Unkeyed: true},
	"document_block_texts":           {Class: RowSecurityOwned, Parents: from{copiedRowOf(requiredRowOf("artifact_versions", `p.artifact_id = t.artifact_id and p.number = t.version`, "true"))}, Unkeyed: true, UpdatesLeaveUnfilled: true},
	"document_block_versions":        {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true, MeetsInOneRow: "a document has one row"},
	"document_blocks":                {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true, UpdatesLeaveUnfilled: true, KeyOrder: []string{"artifact_id", "block_id"}, OrdersRestamp: true},
	"document_edit_notices":          {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"document_indexed_versions":      {Class: RowSecurityOwned, Parents: from{copiedRowOf(requiredRowOf("artifact_versions", `p.artifact_id = t.artifact_id and p.number = t.version`, "true"))}, Unkeyed: true},
	"document_search":                {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"embedding_window_states":        {Class: RowSecurityLink, NobodyWhen: noneOf(windowOwnerOf("owner_key")), Parents: windowOwnerOf("owner_key"), Owner: deploymentOwned, Targets: secondProjectsOf(windowOwnerOf("owner_key")), EachTarget: true},
	"embeddings":                     {Class: RowSecurityLink, NobodyWhen: noneOf(windowOwnerOf("id")), Key: "subject_project", Parents: windowOwnerOf("id"), Owner: deploymentOwned, Targets: secondProjectsOf(windowOwnerOf("id")), EachTarget: true, KeyOrder: []string{"kind", "id"}, LockOrder: 13000, OrdersRestamp: true, GenericPlanStamp: true, PlainStamp: true},
	"going_events":                   {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_requests", `p.id = t.request_id`)}), EachTarget: true},
	"going_plan_landings":            {Class: RowSecurityLink, Parents: from{requiredRowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`, "true")}, Targets: from{secondProjectOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)), copiedRowOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)), copiedRowOf(secondProjectOf(rowOf("going_plan_rows", `p.run_id = t.run_id and p.plan = t.plan and p.row = t.row`)))}, EachTarget: true, CopyChanges: []string{"run_id", "plan", "row"}},
	"going_plan_rows":                {Class: RowSecurityLink, Parents: from{requiredRowOf("going_plans", `p.run_id = t.run_id and p.plan = t.plan`, "true")}, Targets: secondProjectsOf(from{rowOf("going_plans", `p.run_id = t.run_id and p.plan = t.plan`)}), EachTarget: true, KeyOrder: []string{"run_id", "plan", "row"}, LockOrder: 1600},
	"going_plans":                    {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true, KeyOrder: []string{"run_id", "plan"}, LockOrder: 1500},
	"going_request_posts":            {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, Targets: copiedRowsOf(from{commentOf("comment_id"), messageOf("message_id"), secondProjectOf(messageOf("message_id"))}), EachTarget: true, HomeOnly: "the request takes its second projects from these rows, and their policy asks for the request", Changes: from{rowOf("going_requests", `p.id = t.request_id`)}, LockOrder: 1300},
	"going_request_sources":          {Class: RowSecurityLink, Parents: from{requiredRowOf("going_requests", `p.id = t.request_id`, "true")}, EachTarget: true, HomeOnly: "the request takes its second projects from these rows, and their policy asks for the request", Changes: from{rowOf("going_requests", `p.id = t.request_id`)}, LockOrder: 1250},
	"going_requests":                 {Class: RowSecurityLink, Unfound: "it is its writer's own question and copies no item: a project that is missing or that its writer may not see places it with its writer", Parents: from{requiredRowOf("projects", `p.key = t.project`, "nullif(t.project, '') is not null")}, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Targets: copiedRowsOf(secondProjectsOf(from{rowOf("going_request_posts", `p.request_id = t.id`), rowOf("going_request_sources", `p.request_id = t.id`)})), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1200},
	"going_run_events":               {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true},
	"going_run_steps":                {Class: RowSecurityLink, Parents: from{requiredRowOf("going_runs", `p.id = t.run_id`, "true")}, Targets: secondProjectsOf(from{rowOf("going_runs", `p.id = t.run_id`)}), EachTarget: true},
	"going_runs":                     {Class: RowSecurityLink, Unfound: "it is the person's own question and copies no item: an issue that its writer may not see places it with its writer", Parents: from{rowOf("issues", `p.key = t.context ->> 'issue'`), rowOf("projects", `p.key = t.context ->> 'project'`)}, Owner: `'person:' || t.author_login`, Writer: true, WriterActor: "jsonb_build_object('kind', 'user', 'id', t.author_login)", Targets: copiedRowsOf(from{rowOf("issues", `p.key = any(t.issues)`), rowOf("going_runs", `p.id = t.continues`), secondProjectOf(rowOf("going_runs", `p.id = t.continues`))}), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1400},
	"graph_nodes":                    {Class: RowSecurityLink, PlainWhen: `p.state <> 'gone' and p.visibility = 'project'`, Unfound: "a node that is written before its item takes the item's keys with it, and the address of a removed document names its project", Key: "subject_project", Parties: "subject_parties", Parents: nodeItemOf, Owner: nodeOwner, Targets: append(secondProjectsOf(nodeItemOf), namedRoleProjects), EachTarget: true, Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 10000, GenericPlanStamp: true, PlainStamp: true, GenericPlanPropagation: true},
	"item_person_mentions":           {Class: RowSecurityOwned, Parents: from{commentOf("comment_id"), askOf("ask_id"), messageOf("message_id")}, Unkeyed: true},
	"kept_delivery_expiries":         {Class: RowSecurityOwned, Parents: postOf, Unkeyed: true},
	"merge_bot_merges":               {Class: RowSecurityOwned, Parents: from{repositoryOf}, Owner: deploymentOwned, Unkeyed: true},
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
	"outbox_role_copy_expiries":      {Class: RowSecurityOwned, Parents: from{requiredRowOf("events", `p.id = t.event_id`, "true")}, Unkeyed: true},
	"post_body_history":              {Class: RowSecurityOwned, Parents: from{copiedRowOf(commentOf("comment_id")), copiedRowOf(messageOf("message_id"))}, Unkeyed: true},
	"priority_nodes":                 {Class: RowSecurityOwned, Owner: deploymentOwned, Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 2600, GenericPlanStamp: true, GenericPlanPropagation: true},
	"push_waits":                     {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"question_document_revisions":    {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"question_owner_revisions":       {Class: RowSecurityOwned, Parents: from{lateIssueOf("issue_key"), documentOf("artifact_id")}, Unkeyed: true},
	"question_version_revisions":     {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"reference_excerpt_freshness":    {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"reference_excerpt_owed":         {Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Unkeyed: true},
	"route_roster":                   {Class: RowSecurityOwned, Owner: deploymentOwned, Unkeyed: true},
	"session_owners":                 {Class: RowSecurityOwned, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"session_titles":                 {Class: RowSecurityOwned, Owner: `'session:' || t.session_id`, Writer: true, WriterActor: "t.writer_actor"},
	"user_agent_pin":                 {Class: RowSecurityOwned, Unfound: ownSessionMark, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_read":                {Class: RowSecurityOwned, Unfound: ownSessionMark, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_reply_read":          {Class: RowSecurityOwned, Unfound: ownSessionMark, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_state":               {Class: RowSecurityOwned, Unfound: ownSessionMark, Parents: from{sessionOf("session_id")}, Owner: `'session:' || t.session_id`, Unkeyed: true},
	"user_agent_thread_dismissed":    {Class: RowSecurityOwned, Parents: from{messageOf("message_id")}, Unkeyed: true, MeetsInOneRow: "the statement takes one person's threads, and a message gives its keys to one row of each person"},
	"user_ask_snooze":                {Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Unkeyed: true},
	"user_document_reads":            {Class: RowSecurityOwned, Unfound: heldByForeignKey, Parents: from{projectDocumentOf("artifact_id")}, Owner: `'person:' || t.login`, Writer: true, Unkeyed: true},
	"workflow_nodes":                 {Class: RowSecurityOwned, PlainWhen: `p.state <> 'gone' and p.visibility = 'project'`, Unfound: "the write that makes a node also states its issue, and that tuple's insert stamps the node again", Parents: from{rowOf("issues", `p.key = (select newest.to_id from public.workflow_tuples newest where newest.from_kind = t.kind and newest.from_id = t.id and newest.kind = 'part_of' and newest.to_kind = 'issue' order by newest.seq desc limit 1)`)}, Owner: actorOwner("made_by"), Writer: true, WriterActor: "t.made_by", Unkeyed: true, KeyOrder: []string{"kind", "id"}, LockOrder: 9000, GenericPlanStamp: true, GenericPlanPropagation: true},
	"workflow_tuples":                {Class: RowSecurityLink, Parents: from{rowOf("workflow_nodes", `p.kind = t.from_kind and p.id = t.from_id`)}, Owner: actorOwner("who"), Targets: append(from{rowOf("workflow_nodes", `p.kind = t.to_kind and p.id = t.to_id`), rowOf("handoffs", `t.to_kind = 'handoff' and `+uuidNamed("id", "t.to_id"))}, withSecondProjects(itemNamed("to_kind", "to_id"))...), Changes: from{rowOf("workflow_nodes", `p.kind = t.from_kind and p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue'`)}, EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 11000, GenericPlanStamp: true, PlainStamp: true, GenericPlanPropagation: true},

	"agent_sessions":                   {Class: RowSecurityOwned, Owner: `'session:' || t.id`, KeyOrder: []string{"id"}, LockOrder: 100},
	"ask_block_refs":                   {Class: RowSecurityLink, Parents: from{askOf("ask_id")}, Targets: itemLinked("to_kind", "to_id"), EachTarget: true, Unkeyed: true, LockOrder: 9200, GenericPlanStamp: true, PlainStamp: true},
	"block_refs":                       {Class: RowSecurityLink, Parents: from{documentOf("artifact_id")}, Targets: personLinked(), EachTarget: true, Unkeyed: true, LockOrder: 9300, GenericPlanStamp: true, PlainStamp: true, MeetsInOneRow: "whoever writes several links locks each of their targets whose keys can change before the first link, and a change of those keys holds the target first, so the two meet there; an item that is created only now has no row to lock, so a write of two links that already name it can deadlock with its creation: a document's settlement, the backfill and the creation of an issue then run again, and any other request that loses fails with a server error and has to be repeated"},
	"broadcasts":                       {Class: RowSecurityLink, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Targets: copiedRowsOf(from{rowOf("messages", `p.broadcast_id = t.id`), secondProjectOf(rowOf("messages", `p.broadcast_id = t.id`))}), EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 1900},
	"check_result_retractions":         {Class: RowSecurityLink, Parents: from{requiredRowOf("check_results", `p.id = t.result_id`, "true")}, Targets: from{secondProjectOf(rowOf("check_results", `p.id = t.result_id`))}, EachTarget: true},
	"check_result_supersessions":       {Class: RowSecurityLink, Parents: from{requiredRowOf("check_results", `p.id = t.later_result_id`, "true")}, Targets: from{secondProjectOf(rowOf("check_results", `p.id = t.later_result_id`)), requiredRowOf("check_results", `p.id = t.earlier_result_id`, "true"), secondProjectOf(rowOf("check_results", `p.id = t.earlier_result_id`))}, EachTarget: true},
	"check_results":                    {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: append(from{issueOf("check_issue_key"), documentOf("check_artifact_id")}, copiedRowsOf(from{rowOf("check_results", carriedPass), secondProjectOf(rowOf("check_results", carriedPass))})...), EachTarget: true, KeyOrder: []string{"created_at", "id"}, KeyOrderReason: "a carry is written after the pass that it copies, so an earlier result is taken before the carries that take its keys", LockOrder: 600},
	"ci_merged_head_runs":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pull_request")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"comment_block_refs":               {Class: RowSecurityLink, Parents: from{commentOf("comment_id")}, Targets: itemLinked("to_kind", "to_id"), EachTarget: true, Unkeyed: true, LockOrder: 9400, GenericPlanStamp: true, PlainStamp: true},
	"comment_deliveries":               {Class: RowSecurityLink, Parents: from{copiedRowOf(commentOf("comment_id"))}, EachTarget: true, KeyOrder: []string{"comment_id", "target", "attempt"}, LockOrder: 2100},
	"comments":                         {Class: RowSecurityProject, NarrowInsert: true, Parents: from{issueOf("issue_key"), postDocumentOf("artifact_id")}, KeyOrder: []string{"id"}, LockOrder: 500, GenericPlanStamp: true, GenericPlanPropagation: true},
	"delivery_intents":                 {Class: RowSecurityLink, Parents: copiedRowsOf(postOf), Targets: copiedRowsOf(secondProjectsOf(postOf)), EachTarget: true},
	"delivery_pull_requests":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2400},
	"delivery_run_jobs":                {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_run_warnings":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{secondProjectOf(rowOf("delivery_runs", `p.repo = t.repo and p.run_id = t.run_id`))}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"delivery_runs":                    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("pr_number")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "run_id"}, LockOrder: 2525},
	"events":                           {Class: RowSecurityLink, NarrowInsert: true, Unfound: "foreign keys hold its issue and its document, no code removes a comment, a question, a message or an event, and no write logs an event on a file of an agent's conversation, which would give it no project", Key: "subject_project", Parents: copiedRowsOf(from{rowOf("issues", `t.type in ('child.added', 'child.status', 'child.removed') and p.key = t.payload ->> 'child_key'`), recordParent(recordEventTypes), rowOf("projects", `p.key = t.project_key`), issueOf("issue_key"), projectDocumentOf("artifact_id"), rowOf("artifact_versions", `t.type = 'references.published' and `+uuidNamed("artifact_id", "t.payload ->> 'artifact_id'")+` and `+numberNamed("number", "t.payload ->> 'version'")), rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`)}), Owner: actorOwner("actor"), Writer: true, Targets: copiedRowsOf(from{secondProjectOf(rowOf("messages", `t.type like 'message.%' and p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')`))}), Unkeyed: true, KeyOrder: []string{"id"}, LockOrder: 1100, GenericPlanStamp: true},
	"graph_tuples":                     {Class: RowSecurityLink, EveryProjectWhen: tupleIsLink + " and " + tupleLostSource, NobodyWhen: "not (" + tupleIsLink + ") and " + tupleLostSource, Parents: from{rowOf("graph_nodes", `t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id`), rowOf("agent_sessions", `t.to_kind <> 'value' and t.from_kind = 'session' and p.id = t.from_id and not exists (select from public.graph_nodes node where node.kind = 'session' and node.id = t.from_id)`), copiedRowOf(rowOf("graph_nodes", `t.to_kind = 'value' and p.kind = t.from_kind and p.id = t.from_id`))}, Owner: tupleOwner, Targets: append(relationLinked(), secondProjectOf(rowOf("graph_nodes", `t.to_kind <> 'value' and p.kind = t.from_kind and p.id = t.from_id`)), copiedRowOf(secondProjectOf(rowOf("graph_nodes", `p.kind = t.from_kind and p.id = t.from_id`)))), EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 12000, GenericPlanStamp: true, PlainStamp: true},
	"issue_links":                      {Class: RowSecurityLink, Parents: from{issueOf("issue_key")}, Targets: from{issueOf("target_key")}, Unkeyed: true, Surface: "content"},
	"merge_bot_outcomes":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_pull_request_claims":    {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number"), claimedIssue}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_staging_left":           {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number"), rowOf("issues", `p.key = t.issue_key`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_tells":                  {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_bot_tree_checks":            {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{headPullRequestsOf, treeCheckMembersOf, pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_events":              {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_label_writes":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"merge_window_stack_lending":       {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{rowOf("issues", `p.key in (t.lower_issue, t.lender_issue)`)}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"message_block_refs":               {Class: RowSecurityLink, Parents: from{messageOf("message_id")}, Targets: append(itemLinked("to_kind", "to_id"), secondProjectOf(messageOf("message_id"))), EachTarget: true, Unkeyed: true, LockOrder: 9500, GenericPlanStamp: true, PlainStamp: true},
	"message_deliveries":               {Class: RowSecurityLink, Parents: from{copiedRowOf(messageOf("message_id"))}, Targets: from{copiedRowOf(secondProjectOf(messageOf("message_id")))}, EachTarget: true, KeyOrder: []string{"message_id", "attempt"}, LockOrder: 2000},
	"messages":                         {Class: RowSecurityLink, NarrowInsert: true, Unfound: heldByForeignKey + ", and the insert of a question for a rewrite needs its ask", Parents: from{issueOf("issue_key")}, Owner: actorOwner("author"), Writer: true, WriterActor: "t.author", Recipient: "t.target", Answered: rowOf("messages", "p.id = t.in_reply_to"), Targets: copiedRowsOf(from{rowOf("messages", `(t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to`), secondProjectOf(rowOf("messages", `(t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = t.in_reply_to`)), rewrittenAsk}), EachTarget: true, Changes: from{{Table: "broadcasts", On: `p.id = t.broadcast_id`, Late: true, LateWhen: "t.broadcast_id is not null"}}, KeyOrder: []string{"created_at", "id"}, KeyOrderReason: "a reply is written after the message it answers, so an earlier message is taken before the replies that take its keys", LockOrder: 900},
	"priority_tuples":                  {Class: RowSecurityLink, EveryProjectWhen: priorityTupleIsLink + " and " + priorityTupleLostSource, NobodyWhen: "not (" + priorityTupleIsLink + ") and " + priorityTupleLostSource, Parents: from{rowOf("issues", `t.from_kind = 'issue' and p.key = t.from_id`), rowOf("priority_nodes", `p.kind = t.from_kind and p.id = t.from_id`)}, Owner: deploymentOwned, Targets: from{rowOf("issues", `t.to_kind = 'issue' and p.key = t.to_id`), rowOf("priority_nodes", `p.kind = t.to_kind and p.id = t.to_id`)}, EachTarget: true, Unkeyed: true, GenericPlanStamp: true, PlainStamp: true},
	"pull_request_event_window_checks": {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_former_heads":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_heads":               {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{issueOf("issue_key")}, EachTarget: true, Unkeyed: true, TargetOnly: true, KeyOrder: []string{"repo", "number"}, LockOrder: 2300, Upserted: []string{"repo", "number"}},
	"pull_request_link_reads":          {Class: RowSecurityBeside, Beside: pullRequestOf("number"), KeylessReason: "an issue write stores the row, and a stamp of it and a write of the pull request's head would each wait for the other's transaction"},
	"pull_request_reviews":             {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_window_checks":       {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"pull_request_window_facts":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true, MeetsInOneRow: "a pull request has one row"},
	"pull_request_window_files":        {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},
	"refs":                             {Class: RowSecurityLink, EveryProjectWhen: referenceIsLink + " and " + referenceLostSource, NobodyWhen: "not (" + referenceIsLink + ") and " + referenceLostSource, Parents: itemNamed("from_kind", "from_id"), Owner: deploymentOwned, Targets: append(itemLinked("to_kind", "to_id"), secondProjectsOf(itemNamed("from_kind", "from_id"))...), EachTarget: true, Unkeyed: true, LockOrder: 9100, GenericPlanStamp: true, PlainStamp: true, MeetsInOneRow: "whoever writes several references of a source locks their targets first, and the rest is as for block_refs"},
	"search_opened_hits":               {Class: RowSecurityLink, CustomKeyColumns: searchRecordKeyColumns},
	"search_records":                   {Class: RowSecurityLink, CustomKeyColumns: searchRecordKeyColumns},
	"search_text_versions":             {Class: RowSecurityLink, NobodyWhen: "t.project_key = '' and " + noneOf(from{rowOf("asks", "t.kind = 'ask' and p.id::text = t.id"), rowOf("comments", "t.kind = 'comment' and p.id::text = t.id")}), Key: "subject_project", Parents: from{rowOf("projects", "p.key = t.project_key"), lateRowOf("asks", "t.kind = 'ask' and p.id::text = t.id"), rowOf("comments", "t.kind = 'comment' and p.id::text = t.id")}, Targets: secondProjectsOf(from{rowOf("messages", "t.kind = 'message' and p.id::text = t.id")}), EachTarget: true, KeyOrder: []string{"kind", "id", "event_seq"}, LockOrder: 1800},
	"word_questions":                   {Class: RowSecurityLink, Unfound: "it is the person's own question, and its project places it where its definition is gone", Key: "subject_project", NobodyWhen: "t.person is null and " + noneOf(wordQuestionSources), Parents: wordQuestionSources, Owner: `case when t.person is null then 'deployment' else 'person:' || t.person end`, Targets: secondProjectsOf(wordQuestionSources[:2]), EachTarget: true},
	"write_suggestions":                {Class: RowSecurityLink, Parents: from{issueOf("source_issue_key"), documentOf("source_artifact_id"), askOf("source_ask_id")}, Targets: append(from{issueOf("suggested_issue_key"), rowOf("projects", `p.key = t.suggested_project_key`)}, withSecondProjects(itemNamed("suggested_kind", "suggested_id"))...), EachTarget: true},

	"pull_request_window_check_first_reads": {Class: RowSecurityLink, Parents: from{repositoryOf}, Owner: deploymentOwned, Targets: from{pullRequestOf("number")}, EachTarget: true, Unkeyed: true, TargetOnly: true},

	"access_losses":                        {Class: RowSecurityServer, Holds: "a person and a project that they no longer see, for the secrets broker", Requests: true},
	"agent_tokens":                         {Class: RowSecurityServer, Holds: "the projects that a token is held to", Requests: true},
	"artifact_version_pass_owed":           {Class: RowSecurityServer, Holds: "a document whose versions a worker owes a repack", Requests: true, Surface: "content"},
	"artifact_version_pass_sweep":          {Class: RowSecurityServer, Holds: "the document that the version pass's sweep reached, with its progress and remaining row count", Surface: "content"},
	"outbox_role_undelivered_notes":        {Class: RowSecurityServer, Holds: "an event, its issue and its role, until a notice names it"},
	"question_document_removals":           {Class: RowSecurityServer, Holds: "actual removed artifact identities and their removal transactions", Surface: "content", Activated: true},
	"backlink_count_epochs":                {Class: RowSecurityServer, Holds: "the epoch that a change to an ask's counts of any project advances", Requests: true},
	"backlink_counts":                      {Class: RowSecurityServer, Holds: "the counts of references to an ask, and the projects and authors of what refers to it", Requests: true},
	"backlink_marks":                       {Class: RowSecurityServer, Holds: "an ask whose counts changed", Requests: true},
	"backlink_pending":                     {Class: RowSecurityServer, Holds: "an item or a document whose references a count still owes, with the name in a document's address", Requests: true},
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
	"ci_repair_looks":                      {Class: RowSecurityServer, Holds: "a repository and a commit"},
	"ci_repair_outbox":                     {Class: RowSecurityServer, Holds: "GitHub's answer about a check, with its repository and commit"},
	"delivery_changes_pending":             {Class: RowSecurityServer, Holds: "a repository and a ref", Requests: true},
	"delivery_owed_envelopes":              {Class: RowSecurityServer, Holds: "a GitHub event, with its text"},
	"delivery_rank_issue_revisions":        {Class: RowSecurityServer, Holds: "an issue", Requests: true},
	"delivery_rank_project_revisions":      {Class: RowSecurityServer, Holds: "a project", Requests: true},
	"delivery_reconcile_progress":          {Class: RowSecurityServer, Holds: "the repositories that a pass covers", Requests: true},
	"delivery_session_groups":              {Class: RowSecurityServer, Holds: "a group's name, which can be a session's title, and the sessions that made it", Requests: true},
	"delivery_settings":                    {Class: RowSecurityServer, Holds: "the repositories that deliveries leave out", Requests: true},
	"doc_compaction_owed":                  {Class: RowSecurityServer, Holds: "a document that a worker owes a compaction", Requests: true},
	"doc_settlements_pending":              {Class: RowSecurityServer, Holds: "a document whose settlement is owed, and who last edited it", Requests: true},
	"document_scope_questions":             {Class: RowSecurityServer, Holds: "a document, and the asks that its questions lead to", Surface: "content"},
	"document_version_totals":              {Class: RowSecurityServer, Holds: "a document, and the hash of its text", Requests: true},
	"dpop_proofs":                          {Class: RowSecurityServer, Holds: "a request's URL"},
	"event_delivery_publications":          {Class: RowSecurityServer, Holds: "each published event of a person's words, with the times of its write and of its publication", Requests: true},
	"event_delivery_queue":                 {Class: RowSecurityServer, Holds: "each event that waits for its publication, with the issue, the document or the project that owns it", Requests: true},
	"event_delivery_state":                 {Class: RowSecurityServer, Holds: "where each event was sent and is still owed: the subjects, with the projects, issues, sessions and roles that they name", Requests: true},
	"event_recipients":                     {Class: RowSecurityServer, Holds: "the sessions and the roles that an event goes to. Before a request reads or writes it under row security, it needs the keys of the event and of the addressee here, a trigger and a policy", Requests: true},
	"event_recipients_catch_up":            {Class: RowSecurityNone},
	"event_recipients_written":             {Class: RowSecurityServer, Holds: "each event whose write stored its recipients. The write adds its own event, and no request reads one", Requests: true},
	"github_read_attempts":                 {Class: RowSecurityServer, Holds: "a read of a repository, with the kind of its failure", Requests: true},
	"github_read_claims":                   {Class: RowSecurityServer, Holds: "a repository"},
	"github_reader_proofs":                 {Class: RowSecurityServer, Holds: "a repository and a person"},
	"github_repository_generations":        {Class: RowSecurityServer, Holds: "a repository"},
	"github_repository_observations":       {Class: RowSecurityServer, Holds: "provider evidence of repository names and identities"},
	"github_repository_visibility":         {Class: RowSecurityServer, Holds: "a repository"},
	"github_snippet_files":                 {Class: RowSecurityServer, Holds: "a repository, a path and the file's text"},
	"github_snippet_refs":                  {Class: RowSecurityServer, Holds: "a repository and a path"},
	"going_run_grants":                     {Class: RowSecurityServer, Holds: "a run, and the person and the token it acts for", Requests: true},
	"graph_copies_run":                     {Class: RowSecurityServer, Holds: "the block that the run of the removed command `graph-copies` reached, and blocks of the documents that it compared"},
	"issue_facts_computed":                 {Class: RowSecurityServer, Holds: "a project", Requests: true},
	"key_fill_control":                     {Class: RowSecurityServer, Holds: "whether the background key fill is paused, its pace, and how long it is watched", Requests: true, Surface: "content", Activated: true},
	"key_fills":                            {Class: RowSecurityServer, Holds: "the row that a key fill reached", Requests: true},
	"meaning_vectors":                      {Class: RowSecurityServer, Holds: "the vector of an item's text", Requests: true},
	"meaning_vectors_default":              {Class: RowSecurityServer, Holds: "the vector of an item's text", Requests: true, PartitionOf: "meaning_vectors"},
	"anchor_artifact_spelling_fill":        {Class: RowSecurityServer, Holds: "how many comments and asks of all projects a fill rewrote"},
	"meaning_vectors_fill":                 {Class: RowSecurityServer, Holds: "the item that a fill reached", Requests: true},
	"meaning_vectors_owner_repairs":        {Class: RowSecurityServer, Holds: "an item whose vectors a worker owes a repair", Requests: true},
	"meaning_vectors_repeat_queue":         {Class: RowSecurityServer, Holds: "an item whose repeated texts a worker marks again", Requests: true},
	"meaning_vectors_residency":            {Class: RowSecurityServer, Holds: "the partition of a project and its graph", Requests: true},
	"meaning_vectors_stale_sweep":          {Class: RowSecurityServer, Holds: "the item that a sweep reached"},
	"merge_bot_groups":                     {Class: RowSecurityServer, Holds: "every pull request that a merge batch lists, up to a hundred in one row", Requests: true},
	"merge_bot_first_readiness":            {Class: RowSecurityServer, Holds: "a pull request and its first two delivery ranks, each of which names an issue", Requests: true},
	"merge_bot_target_report_chunks":       {Class: RowSecurityServer, Holds: "a part of the report of the tests of a merge batch", Requests: true},
	"merge_bot_build_journal":              {Class: RowSecurityServer, Holds: "the steps of the tests of a merge batch, which lists up to a hundred pull requests", Requests: true},
	"merge_bot_judgements":                 {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_marks":                      {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_outcome_claims":             {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_queue_reads":                {Class: RowSecurityServer, Holds: "every pull request that stood in a merge queue at one read of it", Requests: true},
	"merge_bot_runner_events":              {Class: RowSecurityServer, Holds: "a CI run"},
	"merge_bot_runner_events_parked":       {Class: RowSecurityServer, Holds: "a runner's event, with its text"},
	"merge_bot_staging_claims":             {Class: RowSecurityServer, Holds: "a repository"},
	"merge_bot_staging_prefixes":           {Class: RowSecurityServer, Holds: "a repository and the pull requests of a staging, until the table is dropped", Requests: true},
	"merge_bot_tree_claims":                {Class: RowSecurityServer, Holds: "a repository"},
	"merge_group_cancel_calls":             {Class: RowSecurityServer, Holds: "a repository and a CI run"},
	"merge_group_cancel_events":            {Class: RowSecurityServer, Holds: "a repository, a branch and a commit"},
	"merge_group_cancel_runs":              {Class: RowSecurityServer, Holds: "a repository, a branch and a CI run"},
	"merge_window_base_force_pushes":       {Class: RowSecurityServer, Holds: "a repository and a branch", Requests: true},
	"merge_window_base_moves_owed":         {Class: RowSecurityServer, Holds: "a repository and a branch", Requests: true},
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
	"person_node_notes":                    {Class: RowSecurityServer, Holds: "a person, a session and an item, until the write that names them commits", Requests: true},
	"podview_metric_cache":                 {Class: RowSecurityServer, Holds: "session metric snapshots and the sessions whose metrics readers requested"},
	"pull_request_closes":                  {Class: RowSecurityServer, Holds: "a repository, a pull request and its issue"},
	"pull_request_commit_read_heads":       {Class: RowSecurityServer, Holds: "a repository and a pull request", Requests: true},
	"pull_request_deploys":                 {Class: RowSecurityServer, Holds: "a repository and a pull request, until the table is dropped", Requests: true},
	"pull_request_item_claim_marks":        {Class: RowSecurityServer, Holds: "a pull request whose item claims need settlement and retained head provenance", Owes: true},
	"pull_request_item_heads":              {Class: RowSecurityServer, Holds: "a repository, a pull request and its retained head commits and branches", Placed: "nobody: it holds the projects of the issues that claim its pull request, and none of its own", KeyOrder: []string{"repo", "number", "head_sha", "head_ref", "read_via"}, LockOrder: 2360},
	"pull_request_items":                   {Class: RowSecurityServer, Holds: "a repository, a pull request and its retained item-claim issues", Placed: "nobody: it holds the projects of the issues that claim its pull request, and none of its own", KeyOrder: []string{"repo", "number"}, LockOrder: 2350},
	"pull_request_moves_owed":              {Class: RowSecurityServer, Holds: "a repository and a pull request", Requests: true},
	"pull_request_texts":                   {Class: RowSecurityServer, Holds: "a pull request's title, body and commit messages, until the table is dropped"},
	"push_deliveries":                      {Class: RowSecurityServer, Holds: "an ask, a person and a device's endpoint"},
	"push_subscriptions":                   {Class: RowSecurityServer, Holds: "a person's device, with its endpoint and keys"},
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
	"request_invocation_steps":             {Class: RowSecurityServer, Holds: "the keyed request of each step of a command", Requests: true},
	"request_invocations":                  {Class: RowSecurityServer, Holds: "the id that a person's client gave a command, and a digest of its input", Requests: true},
	"request_key_steps":                    {Class: RowSecurityServer, Holds: "the rows that a keyed request wrote", Requests: true, KeyOrder: []string{"login", "idempotency_key", "id"}, LockOrder: 1700},
	"request_keys":                         {Class: RowSecurityServer, Holds: "a request's path, and its answer's bytes", Requests: true},
	"route_roster_session_projects":        {Class: RowSecurityServer, Holds: "the projects that the listener named for each session: nothing reads them, and the next release drops the table"},
	"row_security_switch":                  {Class: RowSecurityServer, Holds: "whether requests run under the row policies", Requests: true, Surface: "content", Activated: true},
	"search_coverage_counts":               {Class: RowSecurityServer, Holds: "totals over every project", Requests: true},
	"search_coverage_deltas":               {Class: RowSecurityServer, Holds: "changes to the totals over every project", Requests: true},
	"file_text_search_owed":                {Class: RowSecurityServer, Holds: "a file that the search index owes a read"},
	"embedding_queue":                      {Class: RowSecurityServer, Holds: "the text of an item that waits for its vector", Requests: true},
	"embedding_window_membership_owed":     {Class: RowSecurityServer, Holds: "an item whose windows the membership repair has not proved"},
	"embedding_window_membership_repair":   {Class: RowSecurityServer, Holds: "the item that the membership repair's seed reached"},
	"search_upkeep_counts":                 {Class: RowSecurityServer, Holds: "totals over every project"},
	"search_upkeep_enqueues":               {Class: RowSecurityServer, Holds: "an item whose text was queued for its vector"},
	"search_upkeep_issues":                 {Class: RowSecurityServer, Holds: "an issue and whether its vector is of its text"},
	"search_upkeep_mark_texts":             {Class: RowSecurityServer, Holds: "the former text of a document", Requests: true},
	"search_upkeep_marks":                  {Class: RowSecurityServer, Holds: "a changed issue and its title", Requests: true},
	"search_upkeep_state":                  {Class: RowSecurityServer, Holds: "the item that a fill reached", Requests: true},
	"search_upkeep_window_ages":            {Class: RowSecurityServer, Holds: "a text that has a vector", Requests: true},
	"search_item_lengths":                  {Class: RowSecurityServer, Holds: "how many items of a kind there are in every project, and how many words they have", Requests: true},
	"search_items":                         {Class: RowSecurityServer, Key: "subject_project", Source: true, Parents: searchItemParents(), Targets: secondProjectsOf(searchItemParents()), EachTarget: true, Holds: "the names and the text of every project's items", Requests: true, FillRowLimit: 5 * time.Second},
	"search_items_bm25_terms":              {Class: RowSecurityServer, Holds: "the words of a search_items row", Requests: true},
	"search_items_bm25_terms_fill":         {Class: RowSecurityServer, Holds: "the item that a fill reached"},
	"search_items_queue":                   {Class: RowSecurityServer, Holds: "an item that the search index owes a read", Requests: true},
	"search_items_unwritten":               {Class: RowSecurityServer, Holds: "an item whose text an index of search_items may still hold in its memory", Requests: true},
	"search_term_queue":                    {Class: RowSecurityServer, Holds: "the words of an item's former text", Requests: true},
	"search_term_stats":                    {Class: RowSecurityServer, Holds: "a word of a project's items"},
	"search_term_totals":                   {Class: RowSecurityServer, Holds: "how many items of a project its words are counted from"},
	"search_word_counts":                   {Class: RowSecurityServer, Holds: "how many items of a project hold a word", Surface: "relationships", Activated: true},
	"search_word_projects":                 {Class: RowSecurityServer, Holds: "how many items of a project hold a word, and the item that a fill reached", Requests: true, Surface: "relationships", Activated: true},
	"server_process_session_recording":     {Class: RowSecurityServer, Holds: "a server process, and whether it records who uses a session"},
	"session_history_complete":             {Class: RowSecurityServer, Holds: "from when the record of every session's use is complete", Surface: "content", Activated: true},
	"session_moves":                        {Class: RowSecurityServer, Holds: "a session, its person and its Sandbox"},
	"session_projects":                     {Class: RowSecurityServer, Holds: "a session and a project it wrote in"},
	"session_reached_projects":             {Class: RowSecurityServer, Holds: "a session and a project it read"},
	"session_tuple_marks":                  {Class: RowSecurityServer, Holds: "the session whose tuple keys need a walk, and the committed index cursor", Requests: false, Owes: true, KeyOrder: []string{"session_id"}, LockOrder: 150},
	"task_progress_owed":                   {Class: RowSecurityServer, Holds: "an issue whose progress a worker owes a count", Requests: true},
	"task_run_starts_fill_unreadable":      {Class: RowSecurityServer, Holds: "a document version whose text or tasks an earlier release's fill of task run starts could not read, with the class of the error", Surface: "content"},
	"text_tree_rebuild":                    {Class: RowSecurityServer, Holds: "the text that a rebuild reached", Requests: true},
	"text_trees":                           {Class: RowSecurityServer, Holds: "parsed text; requests read only authorized hashes through dispatch_read_display_trees", Requests: true},
	"text_trees_legacy":                    {Class: RowSecurityServer, Holds: "a text, as its parsed tree", Requests: true, PartitionOf: "text_trees", Retirable: true},
	"writing_check_events":                 {Class: RowSecurityServer, Holds: "a write that the writing checks judged, with its actor and project", Requests: true},

	"access_group_members":                     {Class: RowSecurityNone},
	"access_groups":                            {Class: RowSecurityNone},
	"agent_read_tokens":                        {Class: RowSecurityNone},
	"applied_deliveries":                       {Class: RowSecurityServer, Holds: "the id of a GitHub delivery and the name of an effect that it had", Requests: true},
	"block_index_event_cursors":                {Class: RowSecurityNone, Surface: "content"},
	"browser_principals":                       {Class: RowSecurityNone},
	"ci_event_gaps":                            {Class: RowSecurityNone},
	"ci_event_held":                            {Class: RowSecurityServer, Holds: "the id of a GitHub delivery and the name of an effect that waits", Requests: true},
	"ci_event_positions":                       {Class: RowSecurityNone},
	"ci_event_projections":                     {Class: RowSecurityNone},
	"ci_lane_controls":                         {Class: RowSecurityNone},
	"ci_loss_interior_scan":                    {Class: RowSecurityNone},
	"ci_loss_recovery":                         {Class: RowSecurityNone},
	"ci_repair_passes":                         {Class: RowSecurityNone},
	"ci_repair_turns":                          {Class: RowSecurityNone},
	"dashboard_assets":                         {Class: RowSecurityNone},
	"dashboard_build_assets":                   {Class: RowSecurityNone},
	"dashboard_builds":                         {Class: RowSecurityNone},
	"duty_holds":                               {Class: RowSecurityServer, Holds: "the person whose short card runs, beside the names of the server's own duties", Requests: true},
	"duty_lease_generations":                   {Class: RowSecurityServer, Holds: "the name of a server's lease"},
	"duty_passes":                              {Class: RowSecurityNone},
	"embedder_active":                          {Class: RowSecurityNone, Surface: "content"},
	"embeddings_rate_limit":                    {Class: RowSecurityNone, Surface: "content"},
	"embeddings_write_counts":                  {Class: RowSecurityNone, Surface: "content"},
	"meaning_vectors_residency_epochs":         {Class: RowSecurityNone, Surface: "content"},
	"search_upkeep_switched":                   {Class: RowSecurityNone, Surface: "content"},
	"search_upkeep_window_slots":               {Class: RowSecurityNone, Surface: "content"},
	"server_process_search_upkeep":             {Class: RowSecurityNone, Surface: "content"},
	"event_horizon":                            {Class: RowSecurityNone, Surface: "content"},
	"event_delivery_rollout":                   {Class: RowSecurityNone, Surface: "content"},
	"file_text_backlog_turn":                   {Class: RowSecurityNone},
	"github_connections":                       {Class: RowSecurityNone},
	"github_pending_links":                     {Class: RowSecurityNone},
	"github_rate_limits":                       {Class: RowSecurityNone},
	"github_send_allowances":                   {Class: RowSecurityNone},
	"graph_backfill_horizon":                   {Class: RowSecurityNone},
	"index_build_declarations":                 {Class: RowSecurityNone},
	"issue_facts_cursor":                       {Class: RowSecurityNone},
	"machine_login_revocations":                {Class: RowSecurityNone},
	"merge_bot_runner_event_failures":          {Class: RowSecurityNone},
	"merge_bot_runner_event_positions":         {Class: RowSecurityNone},
	"merge_window_event_stream":                {Class: RowSecurityNone},
	"merge_window_file_bootstrap_budget":       {Class: RowSecurityNone},
	"outbox_kept_expiry_cursor":                {Class: RowSecurityNone},
	"people":                                   {Class: RowSecurityNone},
	"podview_metric_refreshes":                 {Class: RowSecurityNone},
	"release_pass_receipts":                    {Class: RowSecurityNone},
	"schema_migrations":                        {Class: RowSecurityNone},
	"search_text_versions_fill":                {Class: RowSecurityNone, Surface: "content"},
	"server_build_announcements":               {Class: RowSecurityNone},
	"server_process_excerpts_owed_by_document": {Class: RowSecurityNone},
	"server_process_fence_protocols":           {Class: RowSecurityNone, Surface: "content"},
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
	"document_block_history":             {Class: RowSecurityOwned, View: true},
	"document_block_text_store":          {Class: RowSecurityOwned, View: true},
	"event_delivery":                     {Class: RowSecurityLink, View: true},
	"event_delivery_outstanding":         {Class: RowSecurityServer, Requests: true, View: true},
	"event_delivery_published":           {Class: RowSecurityServer, Requests: true, View: true},
	"going_request_facts":                {Class: RowSecurityLink, View: true},
	"going_request_nodes":                {Class: RowSecurityLink, View: true},
	"going_request_parts":                {Class: RowSecurityLink, View: true},
	"graph_edges":                        {Class: RowSecurityLink, View: true},
	"merge_window_current_file_lists":    {Class: RowSecurityLink, View: true},
	"pull_request_serving_window_checks": {Class: RowSecurityLink, View: true},

	// Whose rows these hold has to be decided before a project can be private.
	"delivery_rank_order_wakes":              {Class: RowSecurityOpen},
	"issue_close_requests":                   {Class: RowSecurityOpen},
	"issue_continuation_keys":                {Class: RowSecurityOpen},
	"issue_continuations":                    {Class: RowSecurityOpen},
	"issue_list_times":                       {Class: RowSecurityOpen},
	"person_answers":                         {Class: RowSecurityOpen},
	"person_node_hours":                      {Class: RowSecurityOpen},
	"person_nodes":                           {Class: RowSecurityOpen},
	"project_repository_ids":                 {Class: RowSecurityOpen},
	"repository_default_branch_read_retries": {Class: RowSecurityOpen},
	"repository_default_branches":            {Class: RowSecurityOpen},
	"workflow_launch_task_texts":             {Class: RowSecurityOpen},
	"workflow_merge_inclusions":              {Class: RowSecurityOpen},
	"workflow_people_waits":                  {Class: RowSecurityOpen},
	"workflow_plan_cancellation_answers":     {Class: RowSecurityOpen},
	"workflow_review_checks_owed":            {Class: RowSecurityOpen, View: true},
	"workflow_run_report_acceptances":        {Class: RowSecurityOpen},
	"workflow_run_report_refusals":           {Class: RowSecurityOpen},
	"workflow_step_counts":                   {Class: RowSecurityOpen, View: true},
	"workflow_step_fill":                     {Class: RowSecurityOpen},
	"workflow_step_groups":                   {Class: RowSecurityOpen, View: true},
	"workflow_step_order":                    {Class: RowSecurityOpen},
	"workflow_task_attempt_inputs":           {Class: RowSecurityOpen},
	"workflow_task_attempt_keys":             {Class: RowSecurityOpen},
	"workflow_task_attempt_keys_fill":        {Class: RowSecurityOpen},
	"workflow_task_attempts":                 {Class: RowSecurityOpen},
	"workflow_task_carried_heads":            {Class: RowSecurityOpen},
	"workflow_task_ci_failures":              {Class: RowSecurityOpen},
	"workflow_task_defects":                  {Class: RowSecurityOpen},
	"workflow_task_failure_rounds":           {Class: RowSecurityOpen},
	"workflow_task_github_readiness_owed":    {Class: RowSecurityOpen},
	"workflow_task_import_continuations":     {Class: RowSecurityOpen},
	"workflow_task_imports":                  {Class: RowSecurityOpen},
	"workflow_task_issue_lifecycle":          {Class: RowSecurityLink, View: true},
	"workflow_task_pending_ci_failures":      {Class: RowSecurityOpen},
	"workflow_task_pull_requests":            {Class: RowSecurityOpen},
	"workflow_task_readiness_base_tips":      {Class: RowSecurityOpen},
	"workflow_task_readiness_repositories":   {Class: RowSecurityOpen},
	"workflow_task_return_refusals":          {Class: RowSecurityOpen},
	"workflow_task_slots":                    {Class: RowSecurityOpen},
	"workflow_task_take_requests":            {Class: RowSecurityOpen},
	"workflow_task_waits":                    {Class: RowSecurityOpen},
	"check_state_pull_scope_owed":            {Class: RowSecurityServer, Holds: "the issue whose check states are to be read again", Requests: true},
	"qualified_need_activation":              {Class: RowSecurityNone},
	"qualified_need_legacy_instances":        {Class: RowSecurityNone},
}
