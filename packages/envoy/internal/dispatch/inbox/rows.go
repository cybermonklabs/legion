package inbox

import (
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

const (
	KindAsk    = "ask"
	KindThread = "thread"
	KindAgent  = "agent"
)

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

type Entry struct {
	Kind  string
	Index int
	Type  string
	At    time.Time
}

type AskRow struct {
	ID                                            string
	Row                                           Record
	Replies, ReplySides, AskBlocks, CommentBlocks []Record
	Edits, Followers                              []Record
	Reach, Parts, Rewrite, Backlinks              Record
}

type ThreadRow struct {
	ThreadID string
	Row      Record
	Answer   Record
	Rank     Record
}

type AgentRow struct {
	RootID string
	Row    Record
}

type Gates struct {
	Reviews, Requests, Versions []Record
}

type Counts struct {
	AsksWaiting, ThreadsUnread, NeedsYou int
	ByType                               map[string]int
}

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

var AbsentAtACut = []string{"/items/*/thread", "/total", "/counts/asks_waiting", "/counts/threads_unread", "/counts/needs_you", "/counts/by_type"}

type Record struct {
	types *pgtype.Map
	raw   []byte
	plans *plans
}

func (record Record) Held() bool { return record.raw != nil }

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
