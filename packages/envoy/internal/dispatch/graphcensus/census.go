package graphcensus

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// reportedDifferences is how many differences of one direction of one kind the report prints by
// name. The count beside them is every one there is, so a store that drifted by a million rows
// prints a million in its count and twenty rows to start from.
const reportedDifferences = 20

// projection is one kind of the store held against what projects it.
//
// rows is a select of (row_label, node_kind, node_address, digest): one row per projection row,
// naming the node that row says it projects and digesting the fields the row and its node
// share. nodes is a select of (id, digest): one row per node of the kind, digesting the same
// fields as the store holds them, of which the census compares those the store holds present
// (presentNodes). The census holds the two against each other in both directions, so a row with
// no node and a node with no row are each a difference.
//
// The ties of decisions, readings and asks are held triple by triple instead (tuples), so a
// relation that reaches the wrong node or the wrong far end reads as a row and a tuple, each
// named, and every other row of that node reads nothing.
//
// A kind with no projection table takes the set of actors the projected tables name as its rows
// (people and agents below), which is the side that exists for it; a role takes the roles the
// event log ever named as well (addressedRoles), and a session the sessions the event log names
// as followers and as reached (recordedSessions).
type projection struct {
	// name is the kind as the report names it, nodeKind the kind of graph_nodes row it
	// projects and table the relation its rows come from, for the report.
	name     string
	nodeKind string
	table    string
	// note says what this kind's two sides are where that is not the plain one row per node,
	// so the report says what it checked rather than only what it found.
	note string
	rows string
	// nodes is the kind's nodes at any state. It names no state: presentNodes wraps it.
	nodes string
	// tuples, where it is set, holds the kind triple by triple, over the triple of holding node,
	// tuple kind and far end, and nodes is unused. It is a
	// select of (from_kind, from_id, kind, to_kind, to_id): one row per relation of the kind a
	// present node states now (heldTuples). rows then answers (row_label, node_kind, node_address,
	// kind, to_kind, to_id): one row per relation a projection row states, of the node it names.
	// A row no tuple states is a difference named at the row, and a tuple no row projects one
	// named at the tuple, so a tuple moved to the wrong far end reads as the row it left and the
	// tuple it became, and the other rows of that node read nothing.
	tuples string
	// names is a select of one text column, the kind's row side, which the census reads once for
	// the run (readNames) and which rows and pastBound read as $1, rather than reading it again in
	// every statement that reads the rows: a row side that reads the event log scans it, and no
	// index narrows that scan. Two kinds with one names read it once between them, as a role and
	// its page do. It is empty for a kind whose rows read their own table.
	names string
	// authored says names reads as $1, $2 and $3 the kinds, ids and times of storedAuthors
	// (censusAuthors), which the census reads once for the run (readStoredAuthors), as it reads
	// each kind's names once: its arms read the store's log, the largest table, and the person and
	// session kinds would otherwise each read them in their own names.
	authored bool
	// pastBound counts the addresses this kind's row side names that are past the store's bound
	// (graphstore.MaxAddressBytes), which the writers left unprojected on purpose: it is a full
	// `select count(*)`, reads $1 where names is set, and is empty for a kind no address of which
	// can pass the bound. The census reports the count as a class of its own and
	// excludes those addresses from both comparisons, so a row no store entry answers by design
	// is no difference.
	pastBound string
	// unmarked counts the rows of the kind's table that name no node and are no difference: an
	// asks or ask_followers row a process of the release before wrote, which graph_edges' old
	// arms answer until the decisions step's backfill or catch-up marks it. It is a full
	// `select count(*)` of the rows of the kind's own population - an ask's
	// anchor counts the unmarked asks that name a document to anchor to, and its answer those
	// that hold one - so a kind whose every row is unmarked is no empty kind (KindReport.Empty).
	// The row side reads marked rows alone, and the census reports the count as a class of its
	// own, which the handoff's list for the root names as the test of the three old arms. Empty
	// for a kind whose row names no node only by a defect.
	unmarked string
	// owed is a predicate over node.id, a present node of the kind (for a kind held triple by
	// triple, the node holding the tuple), that holds where the node's row is owed by a writer
	// that has not run yet rather than missing: such a node is no node-side difference. Empty for
	// a kind whose every node has its row from the write that stated it.
	owed string
	// rowOwed is the row side's owed predicate, over node, the graph_nodes row a row of the kind
	// names (its columns null where the store holds none), that holds where the row is owed its
	// deletion by a writer that has not run yet rather than standing wrong: such a row is no
	// row-side difference. Empty for a kind every writer of whose rows deletes a row in the write
	// that ends its node.
	rowOwed string
	// nodeLeftOut and rowLeftOut, where they are set, are the two sides' left-out expressions of a
	// kind that holds a block to its rows, over node.id on the node side and over row.document_id,
	// a fifth column its rows read beside the four above, on the row side, that answer the id of
	// the block's document where it still owes its block index and null where it does not
	// (blockNodeOwed, blockRowOwed). A difference either answers a document for is no difference:
	// the census leaves it out and counts it apart (KindReport.LeftOut), which refuses nothing,
	// and dates that document's debt (StoreReport.Overdue). Empty for every other kind.
	nodeLeftOut, rowLeftOut string
	// emptyAgrees says a kind that holds no row, no present node and no unmarked row is no refusal:
	// one of the tie kinds, a decision's, a reading's and an answered or
	// followed ask's, which a deployment holds none of until an agent writes a decision or a
	// person answers an ask. Every other kind is one every store holds rows of, and checking
	// none of it refuses.
	emptyAgrees bool
	// mayBeEmpty says a deployment can hold no row of this kind - no run of the command bar, no
	// lens - so a census that checked zero rows of it proves nothing of it and refuses nothing for
	// it either (Unpopulated leaves it out). The run and frame kinds and the visibility and state
	// kinds of a run, a lens, a finding, a risk, a constraint and a lens kind are such kinds.
	mayBeEmpty bool
}

// KindReport is one kind's census: how many rows and how many present nodes it read, and what
// the two said about each other.
type KindReport struct {
	Kind, NodeKind, Table, Note string
	// Rows and Nodes are how many of each side the census read. Of a kind held triple by triple
	// (Triples), Rows counts the relations its rows state and Nodes the relations the store states.
	Rows, Nodes int64
	// Triples says the kind is held triple by triple (projection.tuples): Nodes counts tuples, a
	// row difference is a row no tuple states and a node difference a tuple no row projects.
	Triples bool
	// RowDifferences and NodeDifferences are how many there are in each direction, and the
	// Reported slices the first reportedDifferences of them, each as its cause and its row.
	RowDifferences, NodeDifferences int64
	ReportedRows, ReportedNodes     []Difference
	// PastBound is how many addresses this kind's row side named that are past the store's bound,
	// each a class of its own and no difference (projection.pastBound).
	PastBound int64
	// CountsUnmarked says the kind holds its table's rows that name no node as a class of their
	// own, and Unmarked is how many there are, none of them a difference (projection.unmarked).
	CountsUnmarked bool
	Unmarked       int64
	// EmptyAgrees says a kind that read no row, no present node and no unmarked row is no refusal
	// (projection.emptyAgrees).
	EmptyAgrees bool
	// MayBeEmpty is the kind's projection.mayBeEmpty: zero rows of it refuse nothing.
	MayBeEmpty bool
	// CountsLeftOut says the kind leaves out its differences in a document that still owes its
	// block index (projection.nodeLeftOut, projection.rowLeftOut), and LeftOut is how many it left
	// out in both directions, none of them a difference.
	CountsLeftOut bool
	LeftOut       int64
}

// Empty reports whether the kind read no row, no present node and no unmarked row, and so holds
// nothing to compare. A table whose rows all name no node yet holds rows still: they are the
// earlier release's, which the census cannot hold to a node until the backfill marks them.
func (k KindReport) Empty() bool { return k.Rows == 0 && k.Nodes == 0 && k.Unmarked == 0 }

// Difference is one disagreement: why it is one, and the row or node it was found at.
type Difference struct{ Cause, At string }

// StoreReport is what the store census found. It is a report and not an error: a census that
// reads a difference has done its job, and the deployment reading it decides.
type StoreReport struct {
	Kinds []KindReport
	// Projects is the project census (ProjectCensus): for each kind whose nodes carry a project
	// or parties, its rows with no node, with a node naming neither, and with a node naming
	// another than the row's. Every count of it refuses the census. ProjectIncomplete names the
	// first of those rows (ProjectComplete), as many as the census names differences of a kind.
	Projects          []ProjectKindReport
	ProjectIncomplete []string
	// Absent is true where the database is no store this build can census (storeAbsence), and
	// AbsentBecause says why: graph_nodes does not exist, or a migration this binary embeds is not
	// applied yet. Every kind's read is this build's, written against the schema its migrations
	// leave, so over such a database the census reads no kind.
	Absent        bool
	AbsentBecause string
	// StoreOnly is, for each tuple kind no table projects (copied_from, moved_to and removed_by),
	// how many the store states now, how many of those reach a far end that does not resolve and
	// how many reach one in a document that still owes its block index (storeOnlyRead). An
	// unresolved far end refuses the census; a count does not, and neither does a far end left out.
	StoreOnly []StoreOnlyReport
	// Dangling is the dangling-citation counter over the restore's work (danglingCitations), and
	// Collisions the collision census of the same work (CollisionsOf), the block ids the restore
	// must change for each issue: both read the census's snapshot, so both answer before the
	// restore moves anything. Neither refuses the census: the returning set counts before the
	// restore by design, and the moved set is a finding the driver that watches it holds to zero.
	Dangling   DanglingReport
	Collisions []Collision
	// Decisions is what the decisions step's third phase still owes (DecisionsCensus), set by the
	// census command from docs' reader of the decisions documents' sections, nil where no caller
	// read it. It refuses nothing.
	//
	// kept for one release: decisions-documents-fn
	Decisions *DecisionsCensus
	// Sizing is what the sizing pass found, or nil when it was not asked for.
	Sizing *SizingReport
	// ReadSeq is the read sequence the census saw: the highest graph_tuples.seq its snapshot
	// holds, which is graph_tuples.seq at the commit the census read, and 0 for a store that
	// holds no tuple or is Absent. R29 of the parent change's specification has a query, a census
	// and an approval each record the read sequence it saw, so storeCensus reads it inside the
	// census's own repeatable-read transaction, in the snapshot every kind is read in. Read on
	// any other snapshot, it could name a tuple a write committed after the census's snapshot was
	// taken, which none of the census's counts saw.
	ReadSeq int64
	// OwedDocuments is how many documents still owe their block index in the census's snapshot
	// (document_block_versions.version null): the documents whose differences of the block and
	// block_ref kinds the census leaves out (KindReport.LeftOut). It refuses nothing, and neither
	// does any count left out: once the block-index reconciliation indexes such a document, it
	// owes nothing and the census reads each of its blocks again.
	OwedDocuments int64
	// LeftOutDocuments is each document, by id and in id order, of which the census left out at
	// least one difference (KindReport.LeftOut): each one still owes its block index.
	LeftOutDocuments []string
	// OwedBound is the age past which a document's block-index debt is a difference (StoreCensus's
	// owedBound), and Overdue each document of LeftOutDocuments whose debt is older than it at the
	// census's snapshot, oldest first, with its owed age (readOverdue, spec R16, "The census").
	// Each such debt is a difference (Differences): a debt the reconciliation has not paid in
	// twenty of its intervals is one a fault keeps owed, and the census would leave out every
	// difference of that document for as long as it stays owed. A document of which nothing is
	// left out is never named, however old its debt: one that holds no markdown version stays
	// owed for ever, and holds no block.
	OwedBound time.Duration
	Overdue   []OwedDebt
}

// OwedDebt is one document's block-index debt as the census dates it (owedSinceRead): the
// document's id, when the uninterrupted debt began, and its age at the census's snapshot.
type OwedDebt struct {
	Document string
	Since    time.Time
	Age      time.Duration
}

// StoreOnlyReport is one tuple kind no table projects: how many relations of it the store states
// now, how many of those reach a far end that does not resolve, and how many the census leaves
// out, because the far end they reach is in a document that still owes its block index, which
// holds no row yet for a block its latest version holds.
type StoreOnlyReport struct {
	Kind                        string
	Tuples, Unresolved, LeftOut int64
}

// Unresolved is how many far ends of the store-only kinds do not resolve, over every such kind.
func (r *StoreReport) Unresolved() int64 {
	var unresolved int64
	for _, kind := range r.StoreOnly {
		unresolved += kind.Unresolved
	}
	return unresolved
}

// ProjectFindings is how many rows and nodes the project census found incomplete over every kind.
func (r *StoreReport) ProjectFindings() int64 {
	var found int64
	for _, kind := range r.Projects {
		found += kind.Findings()
	}
	return found
}

// Rows is how many projection rows the census checked over every kind.
func (r *StoreReport) Rows() int64 {
	var rows int64
	for _, kind := range r.Kinds {
		rows += kind.Rows
	}
	return rows
}

// Differences is how many disagreements the census read over every kind and both directions,
// and how many documents' block-index debts it found older than its bound (Overdue), each of
// which is a difference too.
func (r *StoreReport) Differences() int64 {
	found := int64(len(r.Overdue))
	for _, kind := range r.Kinds {
		found += kind.RowDifferences + kind.NodeDifferences
	}
	return found
}

// LeftOut is how many differences the census left out over every kind, each in a document that
// still owes its block index (KindReport.LeftOut). It refuses nothing.
func (r *StoreReport) LeftOut() int64 {
	var left int64
	for _, kind := range r.Kinds {
		left += kind.LeftOut
	}
	return left
}

// Unpopulated is every kind the census checked no row of, in the order it read them, but a kind
// that may be empty (KindReport.EmptyAgrees) and is: no row, no present node and no unmarked row;
// and but a kind a deployment may hold none of (KindReport.MayBeEmpty).
func (r *StoreReport) Unpopulated() []string {
	var empty []string
	for _, kind := range r.Kinds {
		if kind.Rows == 0 && !kind.MayBeEmpty && !(kind.EmptyAgrees && kind.Empty()) {
			empty = append(empty, kind.Kind)
		}
	}
	return empty
}

// Refused reports whether the census refuses. It passes only where it checked more than zero
// rows of every kind it covers and found no difference in either direction (R19) and no
// block-index debt older than its bound (Overdue), and where every
// far end of a kind no table projects resolves. A total over the kinds is no such proof: two
// empty sides of one kind agree, and one kind's rows say nothing about another's, so a census
// whose comments carried every row would pass while it proved nothing of the blocks, the roles or
// the sessions. One of the tie kinds is one exception: no row, no node and no
// unmarked row of it is a store nothing of that kind was written to yet, and is no refusal
// (projection.emptyAgrees). A table of the earlier release whose rows no backfill has marked yet
// is not that store: its kind checked no row while rows stand, and it refuses. A kind a
// deployment may hold none of - a run and its frames, and the visibility and state of a run, a
// lens, a finding, a risk, a constraint and a lens kind - is the other: it
// refuses nothing on zero rows alone (projection.mayBeEmpty); a driver over a corpus that holds
// them still reads the count.
//
// A database the store does not exist in yet (Absent) has nothing to census. The sizing is taken
// on just such a database (R4 reads before the first migration), and the sizing refuses nothing
// (SizingReport), so there a census with the sizing passes on the sizing alone, and a census
// asked for without it refuses, since it read nothing.
func (r *StoreReport) Refused() bool {
	if r.Absent {
		return r.Sizing == nil
	}
	return len(r.Unpopulated()) > 0 || r.Differences() > 0 || r.ProjectFindings() > 0 || r.Unresolved() > 0
}

// StoreCensus reads the node and tuple store against the tables that project it, in one
// read-only repeatable-read transaction on a connection of its own. It writes nothing: the
// transaction is read only, and every statement it runs is a select, but for the `set local jit =
// off` it opens with and the savepoint the growth pass reads the store's type nodes in
// (installStoreBlockSchema).
//
// A difference is reported by its cause and by the row it was found at, in both directions: a
// projection row naming no node, naming a node the store does not hold or naming one it holds
// gone; a row whose shared fields disagree with its node's; and a node the store holds present
// that no row projects, named with its state.
//
// Two writes can state one fact twice by design and nothing here reads wrong for it: a tuple at
// the source_event sentinel is outside both repeat keys, and the backfill writes every fact it
// cannot date from a row's own event at that sentinel, so two runs at once that both read a row
// before either names its node each append a tuple stating the same fact. The current read takes
// the newest asserting tuple per far end, which is that same fact, and this census counts nodes
// and projection rows rather than tuples.
//
// sizing adds the growth pass (SizingReport), which reads the same snapshot. The growth pass
// reads no table of the store but its type nodes, and those only where the store holds them, so
// it runs on a database this build's migrations have not reached, where the census reads no kind
// and says the store is absent (storeAbsence).
//
// declined is the restore's test of which returns it declines (ReturnDeclined), which the
// dangling-citation counter reads its returning set through: nil where the caller has none, and
// then a census whose restore owes a return of the main shape ends in ErrNoReturnDeclined.
//
// owedBound is the age past which a document's block-index debt is itself a difference (spec
// R16, "The census"; readOverdue). This package cannot read docs, so the caller passes it, as it
// passes declined: docs.BlockIndexOwedBound, twenty of the block-index reconciliation's
// intervals, in every caller but a test that holds the census to a bound of its own.
func StoreCensus(ctx context.Context, databaseURL string, sizing bool, declined ReturnDeclined, owedBound time.Duration) (*StoreReport, error) {
	return storeCensus(ctx, databaseURL, sizing, declined, owedBound, censusHooks{})
}

// OwedRule is how the store census reads the debts of the documents that still owe their block
// index (spec R16, "The census"): the differences of the block and block_ref kinds in such a
// document (projection.nodeLeftOut and projection.rowLeftOut), and the age of its debt
// (readOverdue). Every census but a test's reads OwedRuleLeaveOut; each other rule is a fault of
// one part of it, which StoreCensusForTest takes.
type OwedRule int

const (
	// OwedRuleLeaveOut leaves each such difference out and counts it (KindReport.LeftOut), and
	// names as a difference each document it left one out of whose debt is older than the bound,
	// dated from the earlier of its mark and its first unindexed markdown version (owedSinceRead).
	OwedRuleLeaveOut OwedRule = iota
	// OwedRuleUncounted leaves each out and counts none: a test's fault, which the count a census
	// beside it reads with the rule off tells apart (StoreCensusForTest).
	OwedRuleUncounted
	// OwedRuleNoOverdue names no debt older than the bound: a test's fault, the overdue rule
	// removed.
	OwedRuleNoOverdue
	// OwedRuleAgeFromLatestVersion dates each debt from the document's latest markdown version, as
	// the block-index tick's log dates it (refs.OwedBlockIndexDebts): a test's fault.
	OwedRuleAgeFromLatestVersion
	// OwedRuleEveryOwedDocument names each document that owes its block index whose debt is older
	// than the bound, whether or not the census left a difference of it out: a test's fault.
	OwedRuleEveryOwedDocument
	// OwedRuleAgeWithoutTheMark dates each debt from the version history alone, without the mark
	// (store_owed_at): a test's fault.
	OwedRuleAgeWithoutTheMark
)

// StoreCensusForTest is StoreCensus without the sizing, the debts of the documents that owe their
// block index read under rule, and answers beside its report the kinds as the same census reads
// them again in its own snapshot with the rule of leaving their differences out turned off, each
// such difference a difference as before the rule. A test holds the census's count left out
// (StoreReport.LeftOut) to what that second read reports beyond the first, so a census that left
// out what it did not count, or counted what it did not leave out, fails it.
func StoreCensusForTest(ctx context.Context, databaseURL string, declined ReturnDeclined, owedBound time.Duration, rule OwedRule) (*StoreReport, []KindReport, error) {
	var ruleOff []KindReport
	report, err := storeCensus(ctx, databaseURL, false, declined, owedBound, censusHooks{rule: rule, ruleOff: &ruleOff})
	return report, ruleOff, err
}

// censusHooks are what a test changes of one census. afterKind runs once each kind has been read
// and before anything after it is, on the census's own context, and its error ends the census:
// it is how a test commits a write between two of the census's reads and asks whether the reads
// after it still answer the snapshot the first one took; nil runs nothing. rule is how the census
// reads the debts of the documents that still owe their block index (OwedRule). ruleOff, where it
// is not nil, receives every kind read again in the same snapshot with their differences counted.
type censusHooks struct {
	afterKind func(ctx context.Context, kind string) error
	rule      OwedRule
	ruleOff   *[]KindReport
}

// storeCensus is StoreCensus with hooks, which only a test sets (censusHooks).
func storeCensus(ctx context.Context, databaseURL string, sizing bool, declined ReturnDeclined, owedBound time.Duration, hooks censusHooks) (*StoreReport, error) {
	conn, err := store.Connect(ctx, databaseURL, applicationName)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("open the census snapshot: %w", err)
	}
	defer tx.Rollback(ctx)
	// No statement of the census is JIT-compiled: each kind is one statement of a few dozen
	// subplans that runs once, and a Postgres built with JIT spends seconds compiling it as soon
	// as a table's statistics count its rows.
	if _, err := tx.Exec(ctx, `set local jit = off`); err != nil {
		return nil, fmt.Errorf("turn JIT off for the census snapshot: %w", err)
	}
	report := &StoreReport{OwedBound: owedBound}
	// The store is looked up before any kind is read, so a database this build's migrations have
	// not reached answers that rather than failing at the first statement that names a table or a
	// column one of them adds.
	if report.AbsentBecause, err = storeAbsence(ctx, tx); err != nil {
		return nil, err
	}
	report.Absent = report.AbsentBecause != ""
	if !report.Absent {
		// The highest seq is one probe of graph_tuples' primary key from its end, and reading it
		// in this transaction is what makes it the sequence of the snapshot the kinds are read in
		// (ReadSeq). The documents that owe their block index are read in the same snapshot, as
		// the kinds whose differences in those documents the census leaves out are.
		if err := tx.QueryRow(ctx, `select coalesce(max(seq), 0), (select count(*) from document_block_versions where version is null) from graph_tuples`).
			Scan(&report.ReadSeq, &report.OwedDocuments); err != nil {
			return nil, fmt.Errorf("read the census's read sequence and the documents that owe their block index: %w", err)
		}
		if report.Kinds, report.LeftOutDocuments, err = censusOfKinds(ctx, tx, hooks.afterKind, hooks.rule, false); err != nil {
			return nil, err
		}
		if report.Overdue, err = readOverdue(ctx, tx, report.LeftOutDocuments, owedBound, hooks.rule); err != nil {
			return nil, err
		}
		if hooks.ruleOff != nil {
			if *hooks.ruleOff, _, err = censusOfKinds(ctx, tx, nil, hooks.rule, true); err != nil {
				return nil, err
			}
		}
		if report.StoreOnly, err = readStoreOnly(ctx, tx); err != nil {
			return nil, err
		}
		work, err := ReadRestoreWork(ctx, tx)
		if err != nil {
			return nil, err
		}
		report.Collisions = CollisionsOf(work)
		if report.Dangling, err = danglingCitations(ctx, tx, work, declined); err != nil {
			return nil, err
		}
		if report.Projects, err = ProjectCensus(ctx, tx); err != nil {
			return nil, err
		}
		if report.ProjectFindings() > 0 {
			limit := reportedDifferences
			if report.ProjectIncomplete, err = projectIncomplete(ctx, tx, &limit); err != nil {
				return nil, err
			}
		}
	}
	if sizing {
		sized, err := readSizing(ctx, tx)
		if err != nil {
			return nil, err
		}
		report.Sizing = sized
	}
	return report, nil
}

// readOverdue is each document of leftOutIn, the documents the census left a difference out of,
// whose block-index debt is older than bound at the census's snapshot, oldest first, each dated
// by owedSinceRead and aged against the snapshot's own time (spec R16, "The census"). Every such
// document still owes its block index, since only such a document has a difference left out. A
// test's rule reads it otherwise (OwedRule): none at all, every document that owes its block index
// whether or not a difference of it was left out, or each dated by another time.
func readOverdue(ctx context.Context, tx pgx.Tx, leftOutIn []string, bound time.Duration, rule OwedRule) ([]OwedDebt, error) {
	if rule == OwedRuleNoOverdue {
		return nil, nil
	}
	documents := leftOutIn
	if rule == OwedRuleEveryOwedDocument {
		owed, err := tx.Query(ctx, `select artifact_id::text from document_block_versions where version is null`)
		if err != nil {
			return nil, fmt.Errorf("read the documents that owe their block index: %w", err)
		}
		if documents, err = pgx.CollectRows(owed, pgx.RowTo[string]); err != nil {
			return nil, fmt.Errorf("read the documents that owe their block index: %w", err)
		}
	}
	if len(documents) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, owedSinceRead(rule), documents)
	if err != nil {
		return nil, fmt.Errorf("date the block-index debts of the documents the census left differences out of: %w", err)
	}
	defer rows.Close()
	var overdue []OwedDebt
	for rows.Next() {
		var debt OwedDebt
		var at time.Time
		if err := rows.Scan(&debt.Document, &debt.Since, &at); err != nil {
			return nil, fmt.Errorf("date a document's block-index debt: %w", err)
		}
		if debt.Age = at.Sub(debt.Since); debt.Age > bound {
			overdue = append(overdue, debt)
		}
	}
	return overdue, rows.Err()
}

// owedSinceRead dates the uninterrupted block-index debt of each document of $1 that still owes
// its block index (document_block_versions.version null), answering (artifact_id, since, now) in
// order of since: now is the census's transaction's own time, the snapshot's. The debt runs from
// the earlier of two times (spec R16, "The census"): the debt's mark, store_owed_at, where the
// document holds one, which a later mark keeps (docs' oweDocumentIndexStatement,
// refs.RebuildMarkStatement, docs' roll, StaleBatchMarkStatement and BlockBatchMarkStatement each
// keep the time a mark holds); and the created_at of the document's first markdown version
// numbered above the newest version document_indexed_versions records for it, which every index
// writes, or of its first markdown version where that table records none. So neither a later
// write nor a mark with no new version moves it. Where the document holds neither, the debt runs
// from its latest markdown version, and where it holds no markdown version at all, from its own
// created_at, as the block-index tick dates such a debt (refs.OwedBlockIndexDebts): such a
// document holds no block, so nothing is left out of it and only a test's rule reads it
// (OwedRuleEveryOwedDocument).
//
// A test's rule dates it otherwise: from the latest markdown version alone, as the tick's log does
// (OwedRuleAgeFromLatestVersion), or from the version history without the mark
// (OwedRuleAgeWithoutTheMark).
func owedSinceRead(rule OwedRule) string {
	since := `coalesce(least(b.store_owed_at, first_owed.created_at), latest.created_at, a.created_at)`
	switch rule {
	case OwedRuleAgeFromLatestVersion:
		since = `coalesce(latest.created_at, a.created_at)`
	case OwedRuleAgeWithoutTheMark:
		since = `coalesce(first_owed.created_at, latest.created_at, a.created_at)`
	}
	return `
		select b.artifact_id::text, ` + since + ` as since, now()
		from document_block_versions b
		join artifacts a on a.id = b.artifact_id
		left join lateral (
			select v.created_at from artifact_versions v
			where v.artifact_id = b.artifact_id and v.markdown is not null
			  and v.number > coalesce((select max(i.version) from document_indexed_versions i
			                           where i.artifact_id = b.artifact_id), 0)
			order by v.number limit 1
		) first_owed on true
		left join lateral (
			select v.created_at from artifact_versions v
			where v.artifact_id = b.artifact_id and v.markdown is not null
			order by v.number desc limit 1
		) latest on true
		where b.artifact_id = any($1::uuid[]) and b.version is null
		order by since, b.artifact_id`
}

// storeAbsence says why the database tx reads is no store this build can census, "" where it is
// one. Every read of a kind is written against the schema this build's migrations leave, so the
// census reads the store only over a database that records every migration this binary embeds
// (store.UnappliedMigrations): the release before this one, or its parent's, may hold a store of
// its own - graph_nodes and the rest - without the tables and columns a later migration adds, and
// a census taken there before the rollout migrates it would fail at the first statement that names
// one. graph_nodes missing is said first, since then no store exists at all.
func storeAbsence(ctx context.Context, tx pgx.Tx) (string, error) {
	var missing bool
	if err := tx.QueryRow(ctx, `select to_regclass('graph_nodes') is null`).Scan(&missing); err != nil {
		return "", fmt.Errorf("look up the store: %w", err)
	}
	if missing {
		return "graph_nodes does not exist", nil
	}
	unapplied, err := store.UnappliedMigrations(ctx, tx)
	if err != nil {
		return "", fmt.Errorf("read which of this build's migrations the database has applied: %w", err)
	}
	switch len(unapplied) {
	case 0:
		return "", nil
	case 1:
		return fmt.Sprintf("this build's migration %d is not applied", unapplied[0]), nil
	default:
		return fmt.Sprintf("this build's migration %d is not applied, nor %d after it", unapplied[0], len(unapplied)-1), nil
	}
}

// currentOutOfNodes is two items of a `with recursive` list: name, every relation of the tuple
// kinds kinds out of a node of a kind of nearKinds that the store states now - the newest tuple of
// each, kept while it asserts (graphstore.CurrentTupleRead) - as (from_kind, from_id, kind,
// to_kind, to_id), and name_near, the nodes it reads them out of (relationNodes). It reads each
// such node's tuples of kinds through one probe of graph_tuples_current on (from_kind, from_id,
// kind), stating that index's predicate, which every kind of kinds meets, since each is a relation
// and none is delivered_to.
func currentOutOfNodes(name string, nearKinds, kinds []string) string {
	return relationNodes(name, nearKinds) + `,
	` + name + ` as (
		select held.from_kind, held.from_id, held.kind, held.to_kind, held.to_id
		from ` + name + `_near near
		cross join lateral (
			` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = near.from_kind and t.from_id = near.from_id
			  and `+kindIn("t.kind", kinds)+` and t.to_kind <> '`+graphstore.KindValue+`'`) + `
		) held
		where held.asserted
	)`
}

// statedOutOfNodes is currentOutOfNodes' two items for a read of what the log ever stated: name is
// every node of a kind of nearKinds that ever stated a relation of the tuple kinds kinds, asserted
// now or retracted since, once each, as (from_kind, from_id), and name_near the nodes it reads them
// out of (relationNodes). It probes each node once on graph_tuples_current's (from_kind, from_id,
// kind), as currentOutOfNodes does, and keeps the node where any tuple of kinds out of it stands.
// The probe is a lateral read that ends in `limit 1`, which the planner cannot pull up into the
// join: as an `exists` it is planned as a semi-join that reads every tuple of kinds, keyed by the
// kind alone, however few nodes the walk reaches.
func statedOutOfNodes(name string, nearKinds, kinds []string) string {
	return relationNodes(name, nearKinds) + `,
	` + name + ` as (
		select near.from_kind, near.from_id
		from ` + name + `_near near
		cross join lateral (
			select 1 from graph_tuples t
			where t.from_kind = near.from_kind and t.from_id = near.from_id
			  and ` + kindIn("t.kind", kinds) + ` and t.to_kind <> '` + graphstore.KindValue + `'
			limit 1
		) stated
	)`
}

// relationNodes is the item name_near of a `with recursive` list: every node of a kind of
// nearKinds that states a relation, once each, as (from_kind, from_id), which currentOutOfNodes
// and statedOutOfNodes read their tuples out of. No index of the store's set
// (20261109013400_graph_store.up.sql) leads with a tuple's kind, so a read of every tuple of a
// kind starts from the nodes the kind leaves: the walk takes one probe of graph_tuples_current per
// node on its leading (from_kind, from_id) for the next from_id past the last one. It reads the
// nodes off the log rather than off graph_nodes: a writer states these kinds without stating the
// node they leave (docs' writeFacts states a moved_to out of a heading's address and a removed_by
// out of an ask's node and writes neither node), so a tuple whose near end has no node is read
// all the same. The probe states graph_tuples_current's predicate.
func relationNodes(name string, nearKinds []string) string {
	relations := `t.to_kind <> '` + graphstore.KindValue + `' and t.kind <> '` + graphstore.TupleDeliveredTo + `'`
	return name + `_near (from_kind, from_id) as (
		select first.from_kind, first.from_id
		from (values ('` + strings.Join(nearKinds, `'), ('`) + `')) near_kind (from_kind)
		cross join lateral (
			select t.from_kind, t.from_id from graph_tuples t
			where t.from_kind = near_kind.from_kind and ` + relations + `
			order by t.from_id limit 1
		) first
		union all
		select next.from_kind, next.from_id
		from ` + name + `_near near
		cross join lateral (
			select t.from_kind, t.from_id from graph_tuples t
			where t.from_kind = near.from_kind and t.from_id > near.from_id and ` + relations + `
			order by t.from_id limit 1
		) next
	)`
}

// storeOnlyRead counts, in one statement, every relation of the three kinds no table projects
// that the store states now - the newest tuple of each (near end, far end), kept while it asserts
// - and those of them whose far end does not resolve: a copied_from (a copy's block to the ask it
// was copied from, graphstore.TupleCopiedFrom) resolves to an ask node that is not gone; a
// moved_to (graphstore.TupleMovedTo) to a block that stands, which is one a document_blocks row
// holds, reached at once or through more moved_to tuples, a cycle reaching none, or to an ask
// node that is not gone, as a copied_from does, which ends a chain (the heading of a section that
// cites an answered ask a person removed from its spec); and a removed_by
// (graphstore.TupleRemovedBy, an ask's node to the person who took its block out) to a person node
// of the store. A far end is followed through one tuple fewer than graphstore.MovedToHops, since
// the tuple that names it is the first of the chain a citation of its near end is read through
// (graphstore.MovedTo), so a far end that resolves here is one every resolver reaches from that
// near end. A moved_to from a document's address - the pre-mortem conversion's, from the document
// it retires to the lens it wrote in its place - resolves to that lens where it is not gone, as
// graphstore.MovedTo reads it, and moves no further.
//
// A moved_to whose chain reaches no block that stands but reaches an address in a document that
// still owes its block index (document_block_versions.version null, as typedNodeOwed reads it) is
// left out, a class of its own and not an unresolved far end: such a document holds no row yet for
// a block its latest version holds - one past the deferral bound, or one a build before wrote
// during the roll - and the block-index reconciliation writes it.
//
// The read takes the three kinds' tuples out of every block, ask and document node the log holds
// (currentOutOfNodes), the near ends their writers state them out of - a copied_from and a
// moved_to out of a block, a moved_to out of a document's address, a removed_by out of an ask's
// node - through graph_tuples_current, one probe per node, and a store that holds none of them
// reads three zero counts. It states that index's to_kind predicate, which leaves out no tuple of
// any of them, since none of their far ends is a value.
var storeOnlyRead = `
	with recursive ` + currentOutOfNodes("stated", []string{refs.BlockNodeKind, graphstore.KindAsk, graphstore.KindArtifact},
	[]string{graphstore.TupleCopiedFrom, graphstore.TupleMovedTo, graphstore.TupleRemovedBy}) + `,
	followed (start, kind, address, hops, path) as (
		select far.to_id, far.to_kind, far.to_id, 0, array[far.to_id]
		from (select distinct s.to_kind, s.to_id from stated s where s.kind = '` + graphstore.TupleMovedTo + `') far
		union all
		select f.start, m.to_kind, m.to_id, f.hops + 1, f.path || m.to_id
		from followed f
		join stated m on m.kind = '` + graphstore.TupleMovedTo + `' and m.from_kind = f.kind and m.from_id = f.address
		where f.kind = '` + refs.BlockNodeKind + `' and f.hops < ` + strconv.Itoa(graphstore.MovedToHops-1) + ` and m.to_id <> all(f.path)
		  and not exists (select 1 from document_blocks d where d.node_id = f.address)
	),
	standing as (
		select distinct f.start from followed f
		where f.kind = '` + refs.BlockNodeKind + `' and exists (select 1 from document_blocks d where d.node_id = f.address)
		   or f.kind = '` + graphstore.KindAsk + `' and exists (
			select 1 from graph_nodes ask where ask.kind = '` + graphstore.KindAsk + `' and ask.id = f.address
			  and ask.state <> '` + graphstore.StateGone + `')
	),
	owing as (
		select distinct f.start from followed f
		where f.kind = '` + refs.BlockNodeKind + `' and exists (
			select 1 from artifacts a
			join document_block_versions owed on owed.artifact_id = a.id
			where a.ref_key = split_part(f.address, '#', 1) and owed.version is null)
	),
	resolved as (
		select s.kind, case s.kind
			when '` + graphstore.TupleCopiedFrom + `' then s.to_kind = '` + graphstore.KindAsk + `' and exists (
				select 1 from graph_nodes ask where ask.kind = '` + graphstore.KindAsk + `' and ask.id = s.to_id
				  and ask.state <> '` + graphstore.StateGone + `')
			when '` + graphstore.TupleRemovedBy + `' then s.to_kind = '` + graphstore.KindPerson + `' and exists (
				select 1 from graph_nodes person where person.kind = '` + graphstore.KindPerson + `' and person.id = s.to_id)
			else (s.to_kind in ('` + refs.BlockNodeKind + `', '` + graphstore.KindAsk + `')
			  and exists (select 1 from standing where standing.start = s.to_id))
			  or (s.from_kind = '` + graphstore.KindArtifact + `' and s.to_kind = '` + graphstore.KindLens + `' and exists (
				select 1 from graph_nodes lens where lens.kind = '` + graphstore.KindLens + `' and lens.id = s.to_id
				  and lens.state <> '` + graphstore.StateGone + `'))
		end as resolves,
		s.kind = '` + graphstore.TupleMovedTo + `' and s.to_kind = '` + refs.BlockNodeKind + `'
		  and exists (select 1 from owing where owing.start = s.to_id) as left_out
		from stated s
	)
	select listed.kind, count(r.kind),
	       count(r.kind) filter (where not r.resolves and not r.left_out),
	       count(r.kind) filter (where not r.resolves and r.left_out)
	from (values (1, '` + graphstore.TupleCopiedFrom + `'), (2, '` + graphstore.TupleMovedTo + `'), (3, '` + graphstore.TupleRemovedBy + `')) listed (position, kind)
	left join resolved r on r.kind = listed.kind
	group by listed.position, listed.kind
	order by listed.position`

// readStoreOnly reads the kinds no table projects in the census's snapshot (storeOnlyRead), one
// report for each whether or not the store holds any of it, copied_from first.
func readStoreOnly(ctx context.Context, tx pgx.Tx) ([]StoreOnlyReport, error) {
	rows, err := tx.Query(ctx, storeOnlyRead)
	if err != nil {
		return nil, fmt.Errorf("read the kinds no table projects: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoreOnlyReport, error) {
		var kind StoreOnlyReport
		err := row.Scan(&kind.Kind, &kind.Tuples, &kind.Unresolved, &kind.LeftOut)
		return kind, err
	})
}

// censusOfKinds reads every kind of projections in order, running afterKind after each, under
// rule, or, where ruleOff holds, with the rule of the owed documents off (censusOfKind). Beside
// the kinds it answers each document, by id and in id order, of which a kind left out a
// difference.
func censusOfKinds(ctx context.Context, tx pgx.Tx, afterKind func(ctx context.Context, kind string) error, rule OwedRule, ruleOff bool) ([]KindReport, []string, error) {
	var kinds []KindReport
	var leftOutIn []string
	// A kind's names are read before the first kind that binds them and kept for every kind after
	// it that binds the same ones, as the page kind binds the role kind's. The stored authors are
	// read before the first kind whose names read them and kept for every kind after it.
	read := map[string][]string{}
	var authors *storedWriters
	for _, held := range projections {
		var args []any
		if held.names != "" {
			names, done := read[held.names]
			if !done {
				var bound []any
				if held.authored {
					if authors == nil {
						var err error
						if authors, err = readStoredAuthors(ctx, tx); err != nil {
							return nil, nil, err
						}
					}
					bound = []any{authors.kinds, authors.ids, authors.ats}
				}
				var err error
				if names, err = readNames(ctx, tx, held.name, held.names, bound); err != nil {
					return nil, nil, err
				}
				read[held.names] = names
			}
			args = []any{names}
		}
		kind, documents, err := censusOfKind(ctx, tx, held, args, rule, ruleOff)
		if err != nil {
			return nil, nil, err
		}
		kinds = append(kinds, kind)
		leftOutIn = append(leftOutIn, documents...)
		if afterKind != nil {
			if err := afterKind(ctx, held.name); err != nil {
				return nil, nil, err
			}
		}
	}
	slices.Sort(leftOutIn)
	return kinds, slices.Compact(leftOutIn), nil
}

// censusOfKind reads one kind: how many rows and present nodes there are, and the differences in
// each direction with the first reportedDifferences of them, and how many differences it left
// out (projection.nodeLeftOut, projection.rowLeftOut), and answers beside it the documents it left
// them out of. args are what the kind's rows bind, none but for a kind that binds its names
// (projection.names). ruleOff, a test's, reads the kind as if it left nothing out, and rule
// OwedRuleUncounted, a test's fault, counts none it leaves out.
//
// The counts are scalar subqueries of one statement rather than a round trip each, so a census
// costs one read a kind here. Each subquery is the statement it was on its own, so each is
// planned and streamed exactly as before; each direction's differences are read in one pass that
// counts those it holds and those it leaves out, and names the documents it left them out of
// (foundCounts).
func censusOfKind(ctx context.Context, tx pgx.Tx, held projection, args []any, rule OwedRule, ruleOff bool) (KindReport, []string, error) {
	if ruleOff {
		held.nodeLeftOut, held.rowLeftOut = "", ""
	}
	kind := KindReport{Kind: held.name, NodeKind: held.nodeKind, Table: held.table, Note: held.note,
		Triples: held.tuples != "", CountsUnmarked: held.unmarked != "", EmptyAgrees: held.emptyAgrees,
		MayBeEmpty: held.mayBeEmpty, CountsLeftOut: held.nodeLeftOut != "" || held.rowLeftOut != ""}
	read := sidesOf(held)
	// pastBound and unmarked are each a scalar `select count(*)`, so each is read directly rather
	// than wrapped in a count of its own row; a kind without the class reads zero.
	pastBound, unmarked := held.pastBound, held.unmarked
	if pastBound == "" {
		pastBound = "select 0"
	}
	if unmarked == "" {
		unmarked = "select 0"
	}
	var rowsFound, nodesFound foundSide
	if err := tx.QueryRow(ctx, `select
		(select count(*) from (`+held.rows+`) rows_read),
		(select count(*) from (`+read.nodes+`) nodes_read),
		(`+foundCounts(read.rowsFound)+`),
		(`+foundCounts(read.nodesFound)+`),
		(`+pastBound+`),
		(`+unmarked+`)`, args...,
	).Scan(&kind.Rows, &kind.Nodes, &rowsFound, &nodesFound, &kind.PastBound, &kind.Unmarked); err != nil {
		return KindReport{}, nil, fmt.Errorf("census of %s: %w", held.name, err)
	}
	kind.RowDifferences, kind.NodeDifferences = rowsFound.Held, nodesFound.Held
	if rule != OwedRuleUncounted {
		kind.LeftOut = rowsFound.LeftOut + nodesFound.LeftOut
	}
	var err error
	if kind.RowDifferences > 0 {
		kind.ReportedRows, err = readDifferences(ctx, tx, held.name, read.rowsFound, args)
		if err != nil {
			return KindReport{}, nil, err
		}
	}
	if kind.NodeDifferences > 0 {
		kind.ReportedNodes, err = readDifferences(ctx, tx, held.name, read.nodesFound, args)
		if err != nil {
			return KindReport{}, nil, err
		}
	}
	return kind, slices.Concat(rowsFound.Documents, nodesFound.Documents), nil
}

// foundSide is what one pass over a read of one direction's differences answers (foundCounts):
// how many differences it holds, how many it leaves out, and each document, by id, it left one
// out of.
type foundSide struct {
	Held      int64    `json:"held"`
	LeftOut   int64    `json:"left_out"`
	Documents []string `json:"documents"`
}

// foundCounts is one pass over found, a read of one direction's differences, that answers a
// foundSide as one jsonb value: the differences whose left_out column is null, which it holds,
// those whose column names a document, which it leaves out, and those documents, each once.
func foundCounts(found string) string {
	return `select jsonb_build_object(
			'held', count(*) filter (where found.left_out is null),
			'left_out', count(*) filter (where found.left_out is not null),
			'documents', coalesce(jsonb_agg(distinct found.left_out) filter (where found.left_out is not null), '[]'::jsonb))
		from (` + found + `) found`
}

// leftOutColumn is the left_out column of a read of differences: predicate, over that read's own
// names, one of a kind's left-out predicates (projection.nodeLeftOut, projection.rowLeftOut), which
// answers the id of the document the difference is left out in and null where it is not left out,
// or a null for a kind that leaves none out.
func leftOutColumn(predicate string) string {
	if predicate == "" {
		return `null::uuid as left_out`
	}
	return `(` + predicate + `) as left_out`
}

// kindSides are the reads censusOfKind counts of one kind besides its rows: its node side, and the
// differences in each direction, each of those two a select of (cause, difference_at, left_out).
type kindSides struct{ nodes, rowsFound, nodesFound string }

// sidesOf is held's reads: of a kind held triple by triple its tuples and the rows and tuples
// the other side does not hold, and of any other its nodes not gone and the rows and nodes that
// disagree.
func sidesOf(held projection) kindSides {
	if held.tuples != "" {
		return kindSides{nodes: held.tuples, rowsFound: tripleRowDifferences(held), nodesFound: tupleDifferences(held)}
	}
	return kindSides{nodes: presentNodes(held), rowsFound: rowDifferences(held), nodesFound: nodeDifferences(held)}
}

// presentNodes is the kind's node side bound to every state but gone: a node the store holds gone
// is no node a row may project, and the row side holds it to that separately. Any other state is
// a node a row projects, so a state a later release adds, such as proposed, settled and
// overtaken (R8 of this change), reads here as live does. It answers (kind, id, digest, state):
// the kind's nodes answer (id, digest), each is given the kind here, and its state beside its
// digest, which nodeDifferences names a node with.
func presentNodes(held projection) string {
	return `select present.kind, node.id, node.digest, present.state from (` + held.nodes + `) node (id, digest)
		join graph_nodes present on present.kind = '` + held.nodeKind + `' and present.id = node.id
		                        and present.state <> '` + graphstore.StateGone + `'`
}

// rowDifferences reads the row side against the store: every row that names no node, names one
// the store does not hold, names one it holds gone, or disagrees with its node's digest, but a row
// whose deletion is owed by a writer that has not run yet (projection.rowOwed), each with whether
// the kind leaves it out (projection.rowLeftOut). The gone test is its own cause rather than a
// missing node, because a row projecting a node the store has ended is a different defect from a
// row projecting nothing, and it is the one test of a node's state here: a row may project a node
// at any other state.
func rowDifferences(held projection) string {
	return `
		select case
			when row.node_kind is null or row.node_address is null then 'the row names no node'
			when node.kind is null then 'the row names a node the store does not hold'
			when node.state = '` + graphstore.StateGone + `'
				then 'the row names a node the store holds ' || node.state
			else 'the row and its node disagree: the row digests ' || row.digest
			     || ' and the node ' || coalesce(present.digest, '(none)')
		end as cause,
		row.row_label as difference_at, ` + leftOutColumn(held.rowLeftOut) + `
		from (` + held.rows + `) row (row_label, node_kind, node_address, digest)
		left join graph_nodes node on node.kind = row.node_kind and node.id = row.node_address
		left join (` + presentNodes(held) + `) present (kind, id, digest, state)
			on present.kind = row.node_kind and present.id = row.node_address
		where (row.node_kind is null or row.node_address is null or node.kind is null
		   or node.state = '` + graphstore.StateGone + `'
		   or row.digest is distinct from present.digest)` + rowNotOwed(held)
}

// nodeDifferences reads the store against the row side: every node of the kind not gone that no
// row projects, named with the state it is at, so a live one reads as `a live node no row
// projects`, but a node whose row is owed by a writer that has not run yet (projection.owed), each
// with whether the kind leaves it out (projection.nodeLeftOut). The two sides meet in one sorted
// pass, never in a join. Postgres plans a join of them from each side's estimated rows. Where the
// statistics count no row of a side that holds thousands (a table a bulk write has just filled,
// before autovacuum reads it again), the planner reads one side once for each row of the other.
// The census of a document of 2,002 blocks took 3.9 s that way in a build Job and 0.08 s in one
// pass; on CI's runner a test that takes that census stalled for 20 minutes. The left-out
// predicate is a column and not a filter, a scalar subquery the planner reads once for each node
// no row projects, and it reads no document_blocks row.
func nodeDifferences(held projection) string {
	return `
		select case when node.state ~ '^[aeiou]' then 'an ' else 'a ' end || node.state
		       || ' node no row projects' as cause,
		       node.kind || ' ' || node.id as difference_at, ` + leftOutColumn(held.nodeLeftOut) + `
		from (
			select side.row_side, side.kind, side.id, side.state,
			       bool_or(side.row_side) over (partition by side.id) as projected
			from (
				select false, kind, id, state
				from (` + presentNodes(held) + `) present (kind, id, digest, state)
				union all
				select true, node_kind, node_address, null
				from (` + held.rows + `) row (row_label, node_kind, node_address, digest)
				where row.node_kind = '` + held.nodeKind + `'
			) side (row_side, kind, id, state)
		) node
		where not node.row_side and not node.projected` + notOwed(held)
}

// notOwed is the clause a node-side read of held appends to leave out a node whose row is owed
// (projection.owed), empty for a kind whose every node has its row. It tests the predicate with
// `is not true`, which the planner keeps as a filter of the one sorted pass: a `not exists` would
// be planned as an anti join, which the node side holds none of
// (TestTheCensusNodeSideReadsItsRowsOnceWhateverTheStatistics). The predicate is an exists, so it
// is never null and the two read the same nodes.
func notOwed(held projection) string {
	if held.owed == "" {
		return ""
	}
	return `
		  and (` + held.owed + `) is not true`
}

// rowNotOwed is the clause a row-side read of held appends to leave out a row whose deletion is
// owed (projection.rowOwed), empty for a kind every writer of whose rows deletes them with their
// node. The predicate reads the row's node, joined as node, whose columns are null where the store
// holds none, so a row it does not hold of is kept.
func rowNotOwed(held projection) string {
	if held.rowOwed == "" {
		return ""
	}
	return `
		  and (` + held.rowOwed + `) is not true`
}

// tripleRowDifferences reads the rows of a kind held triple by triple against the store: every
// row that names no node, names one the store does not hold or holds gone, or states a triple no
// tuple of the kind states now, each at the row and the triple it states, but a row whose deletion
// is owed by a writer that has not run yet (projection.rowOwed), each with whether the kind leaves
// it out (projection.rowLeftOut).
func tripleRowDifferences(held projection) string {
	return `
		select case
			when row.node_kind is null or row.node_address is null then 'the row names no node'
			when node.kind is null then 'the row names a node the store does not hold'
			when node.state = '` + graphstore.StateGone + `'
				then 'the row names a node the store holds ' || node.state
			else 'a row no tuple states'
		end as cause,
		row.row_label || ' ' || row.kind || ' -> ' || row.to_kind || ' ' || row.to_id as difference_at, ` + leftOutColumn(held.rowLeftOut) + `
		from (` + held.rows + `) row (row_label, node_kind, node_address, kind, to_kind, to_id)
		left join graph_nodes node on node.kind = row.node_kind and node.id = row.node_address
		where (row.node_kind is null or row.node_address is null or node.kind is null
		   or node.state = '` + graphstore.StateGone + `'
		   or not exists (
			select 1 from (` + held.tuples + `) stated (from_kind, from_id, kind, to_kind, to_id)
			where stated.from_kind = row.node_kind and stated.from_id = row.node_address
			  and stated.kind = row.kind and stated.to_kind = row.to_kind and stated.to_id = row.to_id))` + rowNotOwed(held)
}

// tupleDifferences reads the store's tuples of a kind held triple by triple against its rows:
// every tuple no row states the triple of, at from_kind:from_id kind -> to_kind:to_id, but a tuple
// of a node whose row is owed by a writer that has not run yet (projection.owed), each with
// whether the kind leaves it out (projection.nodeLeftOut).
func tupleDifferences(held projection) string {
	return `
		select 'a tuple no row projects' as cause,
		       node.kind || ':' || node.id || ' ' || node.tie || ' -> ' || node.to_kind || ':' || node.to_id as difference_at,
		       ` + leftOutColumn(held.nodeLeftOut) + `
		from (` + held.tuples + `) node (kind, id, tie, to_kind, to_id)
		where not exists (
			select 1 from (` + held.rows + `) row (row_label, node_kind, node_address, kind, to_kind, to_id)
			where row.node_kind = node.kind and row.node_address = node.id
			  and row.kind = node.tie and row.to_kind = node.to_kind and row.to_id = node.to_id)` + notOwed(held)
}

// readDifferences reads the first reportedDifferences of the differences sql reads that the kind
// does not leave out (its left_out column null), in the order of the row or node each is at and
// then of its cause.
func readDifferences(ctx context.Context, tx pgx.Tx, kind, sql string, args []any) ([]Difference, error) {
	rows, err := tx.Query(ctx, `select found.cause, found.difference_at from (`+sql+`) found
		where found.left_out is null
		order by found.difference_at, found.cause
		limit `+strconv.Itoa(reportedDifferences), args...)
	if err != nil {
		return nil, fmt.Errorf("read the differences of %s: %w", kind, err)
	}
	defer rows.Close()
	var found []Difference
	for rows.Next() {
		var difference Difference
		if err := rows.Scan(&difference.Cause, &difference.At); err != nil {
			return nil, fmt.Errorf("read a difference of %s: %w", kind, err)
		}
		found = append(found, difference)
	}
	return found, rows.Err()
}

// Write prints the report, one `census: store ` line per fact, every difference under its kind,
// the store-only kinds, the dangling-citation counter and the collision census, and the sizing
// after them, ending with the verdict. A kind held triple by triple prints the store's tuple count
// and its rows' triple count, and the differences as the rows no tuple states and the tuples no row
// projects; a kind that leaves out its differences in a document that still owes its block index
// prints how many it left out, and the report how many such documents there are and, as a
// difference of its own, each of those whose debt is older than the bound, with its owed age; a
// store-only kind prints the far ends it leaves out as left_out. It prints counts, digests, kinds,
// times and the addresses of rows, nodes and documents; no body, no actor and no value of an
// attribute leaves the database.
func (r *StoreReport) Write(w io.Writer) { r.write(w, false) }

// WriteVerbose is Write with one line for each citation the dangling-citation counter counted,
// naming its set, the node that cites and the address it cites, under the counter's line.
func (r *StoreReport) WriteVerbose(w io.Writer) { r.write(w, true) }

func (r *StoreReport) write(w io.Writer, verbose bool) {
	if r.Absent {
		fmt.Fprintf(w, "census: store absent (%s): the database is not migrated to this build, so no kind was read\n", r.AbsentBecause)
	}
	for _, kind := range r.Kinds {
		// A kind held triple by triple counts tuples where every other kind counts nodes.
		side := "node"
		if kind.Triples {
			side = "tuple"
		}
		fmt.Fprintf(w, "census: store kind=%s %ss=%s rows=%s table=%s rows_without_a_%s=%s %ss_without_a_row=%s addresses_past_bound=%s\n",
			kind.Kind, side, pgmigrate.Thousands(kind.Nodes), pgmigrate.Thousands(kind.Rows), kind.Table,
			side, pgmigrate.Thousands(kind.RowDifferences), side, pgmigrate.Thousands(kind.NodeDifferences),
			pgmigrate.Thousands(kind.PastBound))
		fmt.Fprintf(w, "census: store kind=%s checks %s\n", kind.Kind, kind.Note)
		if kind.CountsUnmarked {
			fmt.Fprintf(w, "census: store kind=%s unmarked_rows=%s (rows a writer of the release before wrote, which name no node yet and graph_edges' old arms answer)\n",
				kind.Kind, pgmigrate.Thousands(kind.Unmarked))
		}
		switch {
		case kind.EmptyAgrees && kind.Empty():
			fmt.Fprintf(w, "census: store kind=%s holds no row and no %s: nothing of it is written yet, which is no refusal\n", kind.Kind, side)
		case kind.Rows == 0 && kind.MayBeEmpty:
			fmt.Fprintf(w, "census: store kind=%s checked no row, so the census proves nothing of it; a deployment may hold none, so it refuses nothing\n", kind.Kind)
		case kind.Rows == 0:
			fmt.Fprintf(w, "census: store kind=%s checked no row, so the census proves nothing of it\n", kind.Kind)
		}
		writeDifferences(w, kind.Kind, kind.RowDifferences, kind.ReportedRows)
		writeDifferences(w, kind.Kind, kind.NodeDifferences, kind.ReportedNodes)
		if kind.CountsLeftOut {
			fmt.Fprintf(w, "census: store kind=%s left_out_while_owed=%s (differences in a document that still owes its block index, which the block-index reconciliation indexes; they refuse nothing)\n",
				kind.Kind, pgmigrate.Thousands(kind.LeftOut))
		}
	}
	for _, kind := range r.StoreOnly {
		fmt.Fprintf(w, "census: store-only kind=%s tuples=%s unresolved=%s left_out=%s\n",
			kind.Kind, pgmigrate.Thousands(kind.Tuples), pgmigrate.Thousands(kind.Unresolved), pgmigrate.Thousands(kind.LeftOut))
	}
	if !r.Absent {
		writeMoves(w, r.Dangling, r.Collisions, verbose)
		// kept for one release: decisions-documents-fn
		if r.Decisions != nil {
			writeDecisions(w, *r.Decisions)
		}
	}
	writeProjectCensus(w, r.Projects)
	for _, row := range r.ProjectIncomplete {
		fmt.Fprintf(w, "census: project incomplete %s\n", row)
	}
	if !r.Absent {
		writeOverdue(w, r.OwedBound, r.Overdue)
		fmt.Fprintf(w, "census: store documents_owing_block_index=%s differences_left_out=%s owed_past_bound=%s bound_seconds=%.0f\n",
			pgmigrate.Thousands(r.OwedDocuments), pgmigrate.Thousands(r.LeftOut()), pgmigrate.Thousands(int64(len(r.Overdue))), r.OwedBound.Seconds())
		// read_seq is printed whole, without Thousands' separators: it is no count but a position
		// in graph_tuples, and a reader holds it against graph_tuples.seq as a statement writes it.
		fmt.Fprintf(w, "census: store rows_checked=%s differences=%s read_seq=%d\n",
			pgmigrate.Thousands(r.Rows()), pgmigrate.Thousands(r.Differences()), r.ReadSeq)
	}
	if r.Sizing != nil {
		r.Sizing.Write(w)
	}
	empty := r.Unpopulated()
	switch {
	case r.Absent && r.Sizing == nil:
		fmt.Fprintln(w, "census: store REFUSED (the database holds no store of this build, so the census read nothing)")
	case r.Absent:
		fmt.Fprintln(w, "census: store absent, sizing ok")
	case r.Differences() > 0:
		fmt.Fprintf(w, "census: store REFUSED (%s difference(s))\n", pgmigrate.Thousands(r.Differences()))
	case r.ProjectFindings() > 0:
		fmt.Fprintf(w, "census: store REFUSED (%s row(s) whose node names no project or the wrong one, or node(s) no row stands behind;"+
			" run envoy-dispatch backfill-graph-store for the missing, gone and unscoped ones but those naming a party the store"+
			" refuses, and compare each differs row with its node; an orphaned node has no in-band cure, unless an older build's removal made it during a two-build roll,"+
			" which this build's block-index tick then states gone)\n",
			pgmigrate.Thousands(r.ProjectFindings()))
	case r.Unresolved() > 0:
		fmt.Fprintf(w, "census: store REFUSED (%s far end(s) of a kind no table projects do not resolve)\n",
			pgmigrate.Thousands(r.Unresolved()))
	case len(empty) > 0:
		fmt.Fprintf(w, "census: store REFUSED (kind(s) %s checked no row, so the census proves nothing of them)\n",
			strings.Join(empty, ", "))
	default:
		fmt.Fprintln(w, "census: store ok")
	}
}

func writeDifferences(w io.Writer, kind string, total int64, found []Difference) {
	for _, difference := range found {
		fmt.Fprintf(w, "census: store kind=%s difference at %s: %s\n", kind, difference.At, difference.Cause)
	}
	if total > int64(len(found)) {
		fmt.Fprintf(w, "census: store kind=%s and %s more difference(s) not printed\n",
			kind, pgmigrate.Thousands(total-int64(len(found))))
	}
}

// writeOverdue prints the first reportedDifferences of the documents whose block-index debt is
// older than bound, each a difference named with its id, the time its debt began and its owed age
// in whole seconds, and how many more there are.
func writeOverdue(w io.Writer, bound time.Duration, overdue []OwedDebt) {
	for index, debt := range overdue {
		if index == reportedDifferences {
			fmt.Fprintf(w, "census: store owed_past_bound and %s more difference(s) not printed\n",
				pgmigrate.Thousands(int64(len(overdue)-index)))
			return
		}
		fmt.Fprintf(w, "census: store owed_past_bound difference at document %s: its block-index debt runs from %s, owed_age_seconds=%.0f past bound_seconds=%.0f\n",
			debt.Document, refs.OwedTimeText(debt.Since), debt.Age.Seconds(), bound.Seconds())
	}
}
