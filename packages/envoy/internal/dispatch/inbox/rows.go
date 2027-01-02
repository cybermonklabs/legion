// Package inbox reads a person's whole Inbox - the asks that wait on them, the threads they take
// part in, their conversations with agents and the command-bar plans that wait for them, with the
// counts of the Inbox number - in two
// database statements over one snapshot of the tables that hold it (Read). It answers rows, not
// items: each row is the records the older reads of package api scan, which api shapes into the
// items those reads answer, so an entry of the one read is the item the page already reads.
package inbox

import (
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The states, the waiting_on values and the types a Request names.
const (
	StateInbox  = "inbox"
	StateUnread = "unread"

	WaitingOnMe     = "me"
	WaitingOnAnyone = "anyone"

	TypeQuestion = "question"
	TypeDecision = "decision"
	TypeApproval = "approval"
	TypePlan     = "plan"
)

// The kinds of entry: an ask that waits on somebody, a thread the reader takes part in
// (user_threads), a conversation of the reader's with an agent session, and a plan of the reader's
// command-bar run that waits for them.
const (
	KindAsk    = "ask"
	KindThread = "thread"
	KindAgent  = "agent"
	KindPlan   = "plan"
)

// Request is one read of a person's Inbox.
type Request struct {
	// Reader is the person's canonical login (model.CanonicalLogin), and Who the credential that
	// acts for them, which the visibility of a reply's block and an ask's reference count are
	// judged for.
	Reader string
	Who    model.Actor
	// Credential is required: the authenticated actor facts encoded by access.CredentialArgument.
	// Each statement resolves project access from these facts in its own database snapshot.
	Credential []byte
	// AtOwnSignIn and Writer are access.AtOwnSignIn and access.WriterMark of the credential that reads. A plan
	// entry is kept only where its run may be read with them and Credential (goingrun.WaitingPlansOf).
	AtOwnSignIn bool
	Writer      string
	// State is StateInbox or StateUnread. It narrows the thread and agent entries; every ask
	// entry and every plan entry is kept.
	State string
	// WaitingOn decides whose asks: WaitingOnMe, a canonical login, or WaitingOnAnyone.
	WaitingOn string
	// Types keeps the entries of these types, every type where it is empty.
	Types []string
	// Issue or Artifact keeps the entries of one owner, at most one of them; an agent
	// conversation and a plan have no owner.
	Issue    string
	Artifact string
	CheckIns bool
	// CountsOnly answers the counts alone, by two statements that build no entry and answer no
	// total; otherwise the read answers every entry the request keeps and their total.
	CountsOnly bool
	// Trees reads the stored display trees of the page's texts.
	Trees  bool
	Schema pmdoc.Schema
	// RewriteBound is how long an ask's rewrite reads as running (package api's
	// askRewriteBound), which an ask's rewrite is read under.
	RewriteBound time.Duration
}

// Entry is one entry of the Inbox in the order the read answers: its kind, the index of its row
// among the page's rows of that kind, its type and the moment it is ordered by.
type Entry struct {
	Kind  string
	Index int
	Type  string
	At    time.Time
}

// AskRow is one ask entry: the records its item is shaped from, each read by the statement the
// older read sends for it and scanned by that read's scanner.
type AskRow struct {
	ID                                            string
	Row                                           Record
	Replies, ReplySides, AskBlocks, CommentBlocks []Record
	// Edits are its rewordings (asks.EditsStatementUnchecked) and Followers its followers
	// (askrows.FollowersOfUnchecked).
	Edits, Followers []Record
	// Reach is its claimant and route (askrows.ReachesUnchecked), Parts its part ids
	// (refs.AskPartRowsStatement), Rewrite its rewrite (askrows.RewordingsUnchecked) and Backlinks its
	// reference count (refs.AskBacklinkCountRead); each is absent (Held false) where the read holds
	// none, and Parts, Rewrite and Backlinks are never read at a cut.
	Reach, Parts, Rewrite, Backlinks Record
}

// ThreadRow is one thread entry: its row (inboxsql.MyRepliesPageRestFor), the answer of its ask
// where its newest write by somebody else is that answer (inboxsql.MyReplyAnswers), its issue's
// priority rank, and its check-in where it has one that is not removed (inboxsql.PageCheckIns).
type ThreadRow struct {
	ThreadID string
	Row      Record
	Answer   Record
	Rank     Record
	CheckIn  Record
}

// AgentRow is one agent entry: its row (inboxsql.MyAgentRowColumns).
type AgentRow struct {
	RootID string
	Row    Record
}

// PlanRow is one plan entry: its run's row (goingrun.WaitingPlansOf).
type PlanRow struct {
	RunID string
	Row   Record
}

// Gates is what the approval gates of the page's issues are read from: each gate document's
// newest review (inboxsql.GateReviews), its open approval request (inboxsql.GateOpenAsks), and
// each issue's documents with their newest version and retirement (inboxsql.GateVersions).
type Gates struct {
	Reviews, Requests, Versions []Record
}

// Counts are the reader's whole Inbox, whatever the request narrows: the asks that wait on them,
// whose turn it is and that they have not snoozed past now, the unread threads, agent
// conversations included, the command-bar plans that wait for them, their sum, and that sum by
// type.
type Counts struct {
	AsksWaiting, ThreadsUnread, PlansWaiting, NeedsYou int
	ByType                                             map[string]int
}

// Page is what Read answers. Viewer is the present project access the statements read to
// choose their rows, including on a read at a past cut.
type Page struct {
	Entries []Entry
	Asks    []AskRow
	Threads []ThreadRow
	Agents  []AgentRow
	Plans   []PlanRow
	Viewer  model.Viewer
	// Gates are the approval gates of the issues of the page's asks, and under StateInbox of its
	// threads; Titles the stored names of its agent rows' sessions
	// (delivery.ResolveSessionTitlesQuery); Trees the stored display trees of its texts
	// (texttrees.ReadStatement), where the request asks for them.
	Gates  Gates
	Labels []Record
	Titles []Record
	Trees  []Record
	Counts Counts
	// WaitingPlans is the run of each plan that waits for the reader, which PlansWaiting counts,
	// whatever the request narrows; none at a cut.
	WaitingPlans []string
	// Total is how many entries the request's narrowing keeps.
	Total int
	// AsOf is the statement's own time, or the cut.
	AsOf time.Time
	// Absent names, at a cut, the members of the answer the records at the cut do not give
	// (AbsentAtACut); nil at the present.
	Absent []string
	// snapshot is the database snapshot the page was read under (pg_current_snapshot), which both
	// halves must share (Read); ids the id of each entry, beside Entries, which the halves' merge
	// breaks ties by.
	snapshot string
	ids      []string
}

// AbsentAtACut is what a read at a cut leaves out, as members of GET /api/v2/me/inbox's answer
// (its declaration's AbsentFields): every thread and agent entry, which user_threads and the agent marks keep
// no history of, every plan entry, which the command-bar runs keep no history of either, the
// total, which counts those entries too, and every count: the thread and plan counts rest on that
// present state, and the ask counts on the reader's snoozes, which keep no history either.
var AbsentAtACut = []string{"/items/*/thread", "/items/*/plan", "/total", "/counts/asks_waiting", "/counts/threads_unread",
	"/counts/plans_waiting", "/counts/needs_you", "/counts/by_type"}

// Record is one composite record a column of the read's statement holds, read as a row of the
// statement it was spliced from (pgx.Row), so that statement's own scanner reads it: the field
// count is held to the scanner's, and each field is decoded by its own type, as a column of that
// statement would be. A nil destination skips its field, as pgx's rows skip one.
type Record struct {
	types *pgtype.Map
	raw   []byte
	plans *plans
}

// Held says whether the read holds the record at all.
func (record Record) Held() bool { return record.raw != nil }

// FieldCount is how many fields the record has, and 0 for one the read does not hold.
func (record Record) FieldCount() int {
	if record.raw == nil {
		return 0
	}
	return pgtype.NewCompositeBinaryScanner(record.types, record.raw).FieldCount()
}

// Scan reads the record's fields into dest, one destination a field.
func (record Record) Scan(dest ...any) error {
	if record.raw == nil {
		return fmt.Errorf("read a record the statement does not hold into %d fields", len(dest))
	}
	scanner := pgtype.NewCompositeBinaryScanner(record.types, record.raw)
	if fields := scanner.FieldCount(); fields != len(dest) {
		return fmt.Errorf("read a record of %d fields into %d", fields, len(dest))
	}
	for index := 0; scanner.Next(); index++ {
		target := dest[index]
		if target == nil {
			continue
		}
		plan := record.plans.plan(record.types, index, scanner.OID(), target)
		if err := plan.Scan(scanner.Bytes(), target); err != nil {
			return fmt.Errorf("read field %d of a record: %w", index, err)
		}
	}
	return scanner.Err()
}

// plans is the scan plan of each field of the records one column holds, made for its first
// record and kept for every later one: pgx plans each field of a record afresh on every record
// (pgtype.Map.PlanScan memoizes nothing), and a column's records are of one row type, read into
// targets of one type. A field whose type or target type differs from its plan's is planned again,
// as pgx's own rows replan a column whose target changed.
type plans struct {
	fields []fieldPlan
}

type fieldPlan struct {
	oid    uint32
	target reflect.Type
	plan   pgtype.ScanPlan
}

func (p *plans) plan(types *pgtype.Map, index int, oid uint32, target any) pgtype.ScanPlan {
	if p == nil {
		return types.PlanScan(oid, pgtype.BinaryFormatCode, target)
	}
	for len(p.fields) <= index {
		p.fields = append(p.fields, fieldPlan{})
	}
	field := &p.fields[index]
	if targetType := reflect.TypeOf(target); field.plan == nil || field.oid != oid || field.target != targetType {
		*field = fieldPlan{oid: oid, target: targetType, plan: types.PlanScan(oid, pgtype.BinaryFormatCode, target)}
	}
	return field.plan
}

// records is each of raw as a record of one column, sharing one set of plans.
func records(types *pgtype.Map, raw []pgtype.UndecodedBytes) []Record {
	shared := &plans{}
	read := make([]Record, len(raw))
	for index := range raw {
		read[index] = Record{types: types, raw: raw[index], plans: shared}
	}
	return read
}

// ThreadRowsApart is rows with records that share no type map and no scan plans with the page's
// other records, so one goroutine decodes them while others decode the page's other rows: the
// records of one column share one map and one set of plans (records), which are not safe to use at
// once.
func ThreadRowsApart(rows []ThreadRow) []ThreadRow {
	types := pgtype.NewMap()
	row, answer, rank, checkIn := &plans{}, &plans{}, &plans{}, &plans{}
	apart := make([]ThreadRow, len(rows))
	for index, r := range rows {
		apart[index] = ThreadRow{
			ThreadID: r.ThreadID, Row: r.Row.under(types, row), Answer: r.Answer.under(types, answer), Rank: r.Rank.under(types, rank),
			CheckIn: r.CheckIn.under(types, checkIn),
		}
	}
	return apart
}

// under is the record read with types and shared in place of its column's map and plans.
func (record Record) under(types *pgtype.Map, shared *plans) Record {
	if record.raw == nil {
		return record
	}
	return Record{types: types, raw: record.raw, plans: shared}
}
