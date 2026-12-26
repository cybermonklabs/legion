// Package inbox reads a person's whole Inbox - the asks that wait on them, the threads they take
// part in and their conversations with agents, with the counts of the Inbox number - in two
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
	TypeThread   = "thread"
)

// The kinds of entry: an ask that waits on somebody, a thread the reader takes part in
// (user_threads), and a conversation of the reader's with an agent session.
const (
	KindAsk    = "ask"
	KindThread = "thread"
	KindAgent  = "agent"
)

// Request is one read of a person's Inbox.
type Request struct {
	Reader       string
	Who          model.Actor
	Credential   []byte
	State        string
	WaitingOn    string
	Types        []string
	Issue        string
	Artifact     string
	CountsOnly   bool
	Trees        bool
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
	Edits, Followers                              []Record
	Reach, Parts, Rewrite, Backlinks              Record
}

// ThreadRow is one thread entry: its row (inboxsql.MyRepliesPageRestFor), the answer of its ask
// where its newest write by somebody else is that answer (inboxsql.MyReplyAnswers), and its
// issue's priority rank.
type ThreadRow struct {
	ThreadID string
	Row      Record
	Answer   Record
	Rank     Record
}

// AgentRow is one agent entry: its row (inboxsql.MyAgentRowColumns).
type AgentRow struct {
	RootID string
	Row    Record
}

// Gates is what the approval gates of the page's issues are read from: each gate document's
// newest review (inboxsql.GateReviews), its open approval request (inboxsql.GateOpenAsks), and
// each issue's documents with their newest version and retirement (inboxsql.GateVersions).
type Gates struct {
	Reviews, Requests, Versions []Record
}

// Counts are the reader's whole Inbox, whatever the request narrows: the asks that wait on them,
// whose turn it is and that they have not snoozed past now, the unread threads, agent
// conversations included, their sum, and that sum by type.
type Counts struct {
	AsksWaiting, ThreadsUnread, NeedsYou int
	ByType                               map[string]int
}

// Page is what Read answers.
type Page struct {
	Entries  []Entry
	Asks     []AskRow
	Threads  []ThreadRow
	Agents   []AgentRow
	Gates    Gates
	Titles   []Record
	Trees    []Record
	Counts   Counts
	Total    int
	AsOf     time.Time
	Absent   []string
	snapshot string
	ids      []string
}

// AbsentAtACut is what a read at a cut leaves out, as members of GET /api/v2/me/inbox's answer
// (asof.AbsentFields): every thread and agent entry, which user_threads and the agent marks keep
// no history of, the total, which counts those entries too, and every count: the thread counts
// rest on those marks, and the ask counts on the reader's snoozes, which keep no history either.
var AbsentAtACut = []string{"/items/*/thread", "/total", "/counts/asks_waiting", "/counts/threads_unread", "/counts/needs_you", "/counts/by_type"}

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
	row, answer, rank := &plans{}, &plans{}, &plans{}
	apart := make([]ThreadRow, len(rows))
	for index, r := range rows {
		apart[index] = ThreadRow{ThreadID: r.ThreadID, Row: r.Row.under(types, row), Answer: r.Answer.under(types, answer), Rank: r.Rank.under(types, rank)}
	}
	return apart
}

func (record Record) under(types *pgtype.Map, shared *plans) Record {
	if record.raw == nil {
		return record
	}
	return Record{types: types, raw: record.raw, plans: shared}
}
