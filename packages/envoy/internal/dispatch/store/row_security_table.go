package store

import (
	"slices"
	"time"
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

// everyRow is the condition that holds for each row of a table.
const everyRow = "true"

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
// parent takes the lock alone, so the later of the two sees the row of the other.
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
// Holds says what a row of the server's own work names or quotes.
//
// Requests says that a request reads or writes a relation of the server's own work, by name,
// through a view or through a trigger. Where no policy judges such a relation, its rows hold keys and states and no words
// of an item. One that holds words of an item needs ClosedLater as well.
//
// ClosedLater says which request still uses a relation that no request may use in the end, so that nothing closes it
// yet. Row security cannot be turned on while RequestRole has a right on it. rowSecurityClosedLater holds these texts.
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
// AboutAgent names the column of the agent that a row is about. A request reads the row where it is shown that agent,
// whatever keys the row holds.
//
// OwnMark is the SQL condition on the rows that are a person's mark on an agent, everyRow where each is. A request reads and
// writes such a row for its own person alone, and the keys decide about the others.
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
// of the stored row (storedKeysSQL).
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
// one come after the rest, by name.
//
// Leaving names the migration from which on the key fill and the propagations pass the table by, because a later release
// drops it. Its own triggers, rights and policies stay until then, because a server of the release before still writes rows
// into it.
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
	SourceRuleFor                   string
	Repository                      string
	EveryProjectReader              bool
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
	AboutAgent                      string
	OwnMark                         string
	Activated                       bool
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
	Leaving                         string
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
