package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type adviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// adviceDeclinedAsk is one ask of the issue a person declined to answer: its id, the head of the
// question that was asked, and the head of the person's own note, "" where they wrote none. Both
// texts are cut to what the one reader of them prints (declinedAskHeadUnits), so the field costs
// the write no more than the line it becomes.
//
// A type of its own rather than a third field on adviceAsk, which is the item of
// your_open_asks: that shape is published as its own schema (AdviceAsk) and read as a pair by
// the client, and no open ask ever carries a note, so a note on it would be a field every open
// ask serialises empty. The four sentences Dispatch writes beside the note are the same for
// every decline (model.DeclineDispatchWords), so they are the reader's to print once, not
// something to repeat per item.
type adviceDeclinedAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Note     string `json:"note"`
}

type writeAdvice struct {
	IssueStatus             string      `json:"issue_status"`
	SessionWritesSinceHuman *int        `json:"session_writes_since_human,omitempty" description:"The calling session's messages, comments and asks on this issue since the issue's newest event by a person, counted up to 100: 100 means 100 or more. Merge train acceptance records are excluded, and this field is omitted on a record itself."`
	YourOpenAsks            []adviceAsk `json:"your_open_asks"`
	// LegionManagedStatus is whether the Legion daemon owns the issue's status (the issue, or
	// an issue above it, carries the legion label). A pointer, omitted when nil, because it is
	// resolved only where a line depends on it - a session's write on an issue in triage, the
	// one case where the client has advice to drop - and a plain bool would serialise false
	// everywhere else and state, wrongly, that Legion does not own the status. Absent means
	// "not asked", which is what @legion/contracts' optional WriteAdvice.legion_managed_status
	// already expresses.
	LegionManagedStatus *bool `json:"legion_managed_status,omitempty"`
	// documentBlocks is set by a document write whose document reads; nil omits its fields.
	*documentBlocks
	// editBlocks is set by a document edit; nil omits its field.
	*editBlocks
	// SupersededApproval is set by a document write that stored a version replacing the one a
	// person or a plan review had approved; nil (omitted) everywhere else.
	SupersededApproval *supersededApproval `json:"superseded_approval,omitempty"`
	// MovedApprovalRequest is set by a document write that took an open approval request back
	// from the person it waits on; nil (omitted) everywhere else.
	MovedApprovalRequest *movedApprovalRequest `json:"moved_approval_request,omitempty"`
	// DeclinedAsks is each ask of this issue a person declined to answer, so a session about to
	// ask does not ask one of them again. Set only on a write that opens a question (the
	// opensAQuestion its caller passes writeAdvice) and omitted when empty, so a write with
	// nothing to report and a write that was never asked the question look the same to a
	// reader: both have no declined ask to name.
	DeclinedAsks []adviceDeclinedAsk `json:"declined_asks,omitempty"`
	// Suggestions is the related-item check's result, set only on an issue or ask
	// creation; nil (omitted) everywhere else.
	Suggestions *displaymodel.Suggestions `json:"suggestions,omitempty"`
}

// suggestionsOnlyAdvice is the advice of a write with no issue state to report: an ask on an
// unlinked project document, which has no issue status, no writes-since-human count and no
// issue-scoped open-ask list, or an issue or ask write whose write-advice read failed. It still
// carries the related-item check's result (withSuggestions).
type suggestionsOnlyAdvice struct {
	Suggestions *displaymodel.Suggestions `json:"suggestions"`
}

type adviceQueryError struct {
	query string
	err   error
}

func (e *adviceQueryError) Error() string {
	return fmt.Sprintf("%s: %v", e.query, e.err)
}

func (e *adviceQueryError) Unwrap() error {
	return e.err
}

// sessionWriteTypes are the events session_writes_since_human counts, in the order the predicate
// of events_issue_session_writes (migration 20261210003352) names them. The count writes them
// into its text (sessionWritesSinceHumanQuery), so the planner proves that predicate under the
// generic plan too: a change of this list needs a new index whose predicate holds the new list.
var sessionWriteTypes = []string{"message.created", "comment.created", "ask.opened"}

// Programs read these record lines; no person is meant to answer them. Postgres matches them too
// (sessionWritesSinceHumanQuery), and its regular expressions take no scoped (?i:...) group, so
// the commit's hex classes take upper case themselves.
var cadenceRecordLineForms = []string{
	`^Accepted for the merge train: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+ at ` + strings.ReplaceAll(commitid.Hex, "a-f", "a-fA-F") + `$`,
}

var cadenceRecordLinePattern = regexp.MustCompile(strings.Join(cadenceRecordLineForms, "|"))

func isCadenceRecord(body string) bool {
	firstLine, _, _ := strings.Cut(body, "\n")
	return cadenceRecordLinePattern.MatchString(firstLine)
}

// sessionWritesSinceHumanQuery counts the calling session's ($2) messages, comments and asks on
// the issue ($1) since the issue's newest event by a person, up to
// contracts.SessionWritesSinceHumanMax, the number at which the `dispatch` command's cadence line
// says "or more". That event's id is one walk back through events_issue_person_events (migration
// 20261210003351), and the writes after it one walk back through events_issue_session_writes
// (20261210003352), newest first, that stops after the cap's number of counted writes. The walk
// also reads record comments, which do not count, and it may pass index entries and heap row
// versions that are dead or that the write's snapshot does not see. What bounds the read is the
// 500 ms statement_timeout of the advice's savepoint
// (adviseWrite), past which the advice is omitted and the write commits without it. Each half
// writes its index's predicate as the migration writes it, the type list among them, and its
// strict = on issue_key proves the predicate's issue_key is not null, so both are read through
// their indexes under the generic plan a prepared statement settles on as well as under a plan
// made for the values (TestSessionWritesSinceHumanReadsThroughItsIndexes).
var sessionWritesSinceHumanQuery = `
	select count(*) from (
		select from events
		where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
		  and type in (` + store.QuoteLiterals(sessionWriteTypes) + `)
		  and (type <> 'comment.created' or not coalesce(
			split_part(payload->>'body', E'\n', 1) ~ any(array[` + store.QuoteLiterals(cadenceRecordLineForms) + `]), false
		  ))
		  and id > (
			select coalesce(max(id), 0) from events
			where issue_key = $1 and actor->>'kind' = 'user'
		  )
		order by id desc
		limit ` + strconv.Itoa(contracts.SessionWritesSinceHumanMax) + `
	) writes
`

// adviceOpenAskLimit is how many of the caller's open asks your_open_asks names: the oldest two,
// enough to tell a session it is waiting on answers without listing a backlog.
const adviceOpenAskLimit = 2

// adviceAsks is how a write moves the asks your_open_asks names, which its own read cannot see:
// the read runs in the write's read phase, before the write's statements (writeAdvice), so a
// close's withdrawals and a reopen's restorations are queued rather than written. excluded names
// the asks the answer leaves out - the ask the write is about, which it never echoes back, and
// the asks a close withdraws, whose rows the read still finds open - and opened the ids of the
// asks a reopen restores, whose rows the read still finds resolved; a write names an ask in at
// most one of them. A restoration writes back an ask's state, its answer and its resolution and
// nothing else (prepareRestoration), so a restored row's question, author and created_at already
// read as they would after the write, and the query itself takes both sets, in its own order and
// under its own cap.
type adviceAsks struct {
	excluded []string
	opened   []string
}

// computeWriteAdvice runs the issue-scoped advice queries for a session's write. Two of them are
// about the calling session itself - its own writes since the last human event, its own open
// asks - so writeAdvice calls this only for a session actor. The third, the asks of the issue a
// person declined to answer, runs only where opensAQuestion says this write is about to put
// another question to a person: the ask route, and an edit of one of the issue's documents that
// adds an ask block. The fourth, whether Legion owns the issue's status, runs only on an issue
// whose status is triage: that is the only line the answer decides, so an ordinary write on an
// ordinary issue gains no query at all. status is the issue's status as the write committed it,
// the same value writeAdvice reports. route names the caller for the two queries whose failed
// read is logged rather than returned (declinedAsksAdvice, legionManagedStatusAdvice). appending is
// the event the write appends after the advice is read (writeAdvice), and moved what the write
// moves about the issue's open asks (adviceAsks). row is the issue row as the write leaves it
// when the write reads its advice before it writes that row (writeAdviceBefore), nil to read
// the stored one.
func (s *server) computeWriteAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	moved adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *adviceIssueRow,
) (*writeAdvice, error) {
	advice := &writeAdvice{YourOpenAsks: []adviceAsk{}, IssueStatus: status}
	if err := s.runAdviceQueryHook(ctx, tx, "session_writes_since_human"); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	count := 0
	if err := tx.QueryRow(ctx, sessionWritesSinceHumanQuery, issueKey, actor.ID).Scan(&count); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	// The write's own event is not appended yet (writeAdvice), and it is the session's newest
	// write: under the issue's owner lock no other event of the issue commits before it, and the
	// write appends no human event, so the count it would have read after the append is one more,
	// up to the cap.
	if slices.Contains(sessionWriteTypes, appending) {
		count = min(count+1, contracts.SessionWritesSinceHumanMax)
	}
	advice.SessionWritesSinceHuman = &count
	if err := s.runAdviceQueryHook(ctx, tx, "your_open_asks"); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	// An ask is open as its node holds it (asks.NodeStateOf), as every read of an answer reads it
	// (R3): the read takes one issue's asks, so it picks by the node alone.
	rows, err := tx.Query(ctx, `
		select id::text, question from asks a
		where issue_key = $1
		  and author->>'kind' = 'session' and author->>'id' = $2
		  and ((`+asks.NodeStateOf("a")+` = 'open' and id::text <> all(coalesce($3::text[], '{}')))
		    or id::text = any(coalesce($5::text[], '{}')))
		order by created_at, id
		limit $4
	`, issueKey, actor.ID, moved.excluded, adviceOpenAskLimit, moved.opened)
	if err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	defer rows.Close()
	for rows.Next() {
		var ask adviceAsk
		if err := rows.Scan(&ask.ID, &ask.Question); err != nil {
			return nil, &adviceQueryError{query: "your_open_asks", err: err}
		}
		advice.YourOpenAsks = append(advice.YourOpenAsks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	// The issue's declined asks, for a write that opens a question. A failed read is not fatal to
	// the advice either (declinedAsksAdvice).
	if opensAQuestion {
		if advice.DeclinedAsks, err = s.declinedAsksAdvice(ctx, tx, route, issueKey); err != nil {
			return nil, err
		}
	}
	if status == model.IssueStatusTriage {
		if advice.LegionManagedStatus, err = s.legionManagedStatusAdvice(ctx, tx, route, issueKey, row); err != nil {
			return nil, err
		}
	}
	return advice, nil
}

// legionManagedStatusAdvice answers whether Legion owns the issue's status for a write's advice,
// or nil when the walk failed. It is the last step of computeWriteAdvice and, with the declined
// asks read before it, one of the two whose failed read the advice survives: the two reads at the
// top are what a session asked for, while this one decides a single line, and every issue is
// created in triage, so failing the advice with it would put a third failure mode on the path
// that runs for every session-authored `dispatch issue`. What that would cost a creation is its
// issue state alone: the related-item check runs after the write commits whatever the advice
// answered, and rides a suggestions-only advice when it failed (withSuggestions). Nothing runs
// after this step, so the advice already assembled is complete without it.
//
// The walk reads on a savepoint of its own inside the advice's (readOnSavepoint, which says what
// such a nested read sets and what its end costs), because a failed statement aborts the
// transaction it ran in: run directly on the advice's savepoint, its failure would also fail the
// statement_timeout reset that follows it (readUnderBound), and the advice would be dropped
// anyway. A failed walk is logged once, in the shape every omitted advice query takes. A walk
// whose savepoint was lost (readOnSavepoint's lostErr) is the advice's failure instead, and
// returned as one: no statement of the advice can run after it.
func (s *server) legionManagedStatusAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string, row *adviceIssueRow) (*bool, error) {
	var managed bool
	readErr, lostErr := readOnSavepoint(ctx, tx, func(walk pgx.Tx) error {
		if err := s.runAdviceQueryHook(ctx, walk, "legion_managed_status"); err != nil {
			return err
		}
		var err error
		if row != nil {
			managed, err = legionManagedStatusOfRow(ctx, walk, issueKey, row.project, row.parent, row.labels)
		} else {
			managed, err = legionManagedStatus(ctx, walk, issueKey)
		}
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "legion_managed_status", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.logAdviceError(route, issueKey, "legion_managed_status", readErr)
		return nil, nil
	}
	return &managed, nil
}

// declinedAsksAdvice is each ask of issueKey a person declined to answer, for the advice of a
// write that is about to open another question, or nil when the read failed. It names every one
// of them, oldest first, because R6 asks for each declined ask of the issue: a row cap would
// silently drop exactly the question the session is about to put again, which is the one thing
// this field exists to prevent. What bounds the read is the 500 ms statement_timeout the advice
// holds every query of a write to, not a count of rows.
//
// It reads on a savepoint of its own inside the advice's, and a failed read is not fatal to the
// advice while a lost savepoint is, all for the reasons legionManagedStatusAdvice gives for its
// own. What a failed read costs here is the reminder alone: the two reads before it are what the
// calling session asked about - the write it just made, and its own open asks - while this one
// only keeps it from asking again what a person has already refused to answer.
func (s *server) declinedAsksAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string) ([]adviceDeclinedAsk, error) {
	var declined []adviceDeclinedAsk
	readErr, lostErr := readOnSavepoint(ctx, tx, func(read pgx.Tx) error {
		var err error
		declined, err = s.readDeclinedAsks(ctx, read, issueKey)
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "declined_asks", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.logAdviceError(route, issueKey, "declined_asks", readErr)
		return nil, nil
	}
	return declined, nil
}

// declinedAskHeadUnits is how much of a declined ask's question and of the person's note the
// reminder carries, in UTF-16 units. The one reader of the field, declinedAskLines in
// packages/envoy-client/src/related-check.ts, prints what it was sent and cuts nothing itself;
// this number is held equal to QUESTION_HEAD in packages/envoy-client/src/ask-answer.ts, the
// length every other surface quotes a question at, so the field carries exactly what the line
// shows, and neither side can grow the other's cost by itself. Every declined ask of the issue
// is still named, and the whole note stands at the ask's own link, which the same line prints.
const declinedAskHeadUnits = 200

// declinedAskHead is the server's copy of the client's textHead (packages/envoy-client/src/
// ask-answer.ts), which read the whole text until this read began cutting it: the text on one
// line, runs of whitespace collapsed to a single space and the ends trimmed, cut to
// declinedAskHeadUnits UTF-16 units with an ellipsis where it was cut, so a reader is never
// shown a sentence that stops for no reason.
//
// The cut is text.HeadUnits16's, in the unit the rest of this package bounds a text in, of
// whole runes, so a character whose UTF-16 form is a surrogate pair is carried whole or not at all
// (model.EventBody cuts the same way). A combining sequence can still be cut in two, exactly as
// textHead's own slice cuts one: the two sides agree, and the mark that is left behind sits on the
// ellipsis.
func declinedAskHead(body string) string {
	head, cut := text.HeadUnits16(strings.Join(strings.Fields(body), " "), declinedAskHeadUnits)
	if cut {
		return head + "…"
	}
	return head
}

// declinedResolution is the SQL predicate, on resolution, an ask's resolution as its node holds it
// (asks.NodeResolutionOf), that holds for an ask a person declined to answer
// (model.AskResolutionDeclined), as withdrawnAsk is the one for an ask a close withdrew. The
// resolution is read off the node, as every read of an answer reads it (R3); it is none on an ask
// the node holds other than resolved.
const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

// readDeclinedAsks is declinedAsksAdvice's read, apart so its rows are closed before the
// savepoint they were read on is rolled back. Nil, not an empty list, where the issue holds no
// declined ask: the field is omitted rather than sent empty.
//
// The cut is here rather than in the statement because what it must match is the reader, not
// the database: Postgres counts code points where the reader counts UTF-16 units, its
// whitespace classes are not JavaScript's, and the ellipsis would be a CASE over a second
// length call - three near-misses of textHead where Go matches it in one pass. What crosses
// from Postgres whole is a read of rows the query already fetched, inside the 500 ms the
// advice bounds every query to; what the cut saves is the write's own answer, which every
// session on the issue pays for.
func (s *server) readDeclinedAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]adviceDeclinedAsk, error) {
	if err := s.runAdviceQueryHook(ctx, tx, "declined_asks"); err != nil {
		return nil, err
	}
	// The note is the resolution's reason, which a person who wrote none leaves empty.
	rows, err := tx.Query(ctx, `
		select a.id::text, a.question, coalesce(r.resolution->>'reason', '')
		from asks a
		cross join lateral (select `+asks.NodeResolutionOf("a")+` as resolution) r
		where a.issue_key = $1 and r.`+declinedResolution+`
		order by a.created_at, a.id
	`, issueKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var declined []adviceDeclinedAsk
	for rows.Next() {
		var ask adviceDeclinedAsk
		if err := rows.Scan(&ask.ID, &ask.Question, &ask.Note); err != nil {
			return nil, err
		}
		ask.Question = declinedAskHead(ask.Question)
		ask.Note = declinedAskHead(ask.Note)
		declined = append(declined, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return declined, nil
}

func (s *server) runAdviceQueryHook(ctx context.Context, tx pgx.Tx, query string) error {
	if s.adviceQueryHook == nil {
		return nil
	}
	return s.adviceQueryHook(ctx, tx, query)
}

// writeAdvice answers what a write tells its caller about the issue it wrote. A write joined to a
// document ledger reads it in its read phase, before Commit runs its writes, so its queries hold no
// transaction id (INFRA-636), and its own event is not in the table yet. appending names the event
// the write appends for actor after this read - "" for none, or for a write that appends before
// it reads its advice - and a counted one (sessionWriteTypes) is counted as if appended, so the
// answer is the one the same read gave after the append. asks names the asks the write moves,
// which the read finds as they stood (adviceAsks).
//
// opensAQuestion says the write is about to put a question to a person, which is what the
// issue's declined asks are read for (computeWriteAdvice): the ask route passes true, a
// document edit passes whether its ops added an ask block, and every other write passes false
// and runs no such read.
func (s *server) writeAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
) *writeAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, appending, opensAQuestion, nil)
}

// adviceIssueRow is the part of an issue row a write's advice reads - its project, its parent and
// its labels, which the walk for who owns the issue's status starts from
// (legionManagedStatusOfRow) - as the write leaves the row.
type adviceIssueRow struct {
	project string
	parent  *string
	labels  []string
}

// writeAdviceBefore is writeAdvice for a write that reads its advice before it writes the issue
// row the advice describes, so that the advice runs before the write's first statement and holds
// no transaction id (INFRA-636): a create, whose row does not exist yet, and a patch, which may
// change the row's labels, its parent or its status. status and row are the row as the write
// leaves it, and asks what it moves about the issue's open asks (adviceAsks), so the answer is
// the one the same read gave after the write; the write appends no counted event, puts no
// question to a person, and a new issue has neither events nor asks.
func (s *server) writeAdviceBefore(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	status string,
	row adviceIssueRow,
	asks adviceAsks,
) *writeAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, "", false, &row)
}

// adviseWrite is writeAdvice and writeAdviceBefore: row nil reads the stored issue row.
func (s *server) adviseWrite(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *adviceIssueRow,
) *writeAdvice {
	// A person's write has no advice query to run - every one of them is about the calling
	// session, and the triage line this answers is about what a session is told - so it is
	// answered here, outside the savepoint and the two statement_timeout statements that would
	// otherwise run inside the write's own transaction while it holds the issue's owner lock.
	// Such a write still gets the triage advice, which is true for a reader who may move the
	// status. Two kinds of actor reach a write: a session, which every bearer naming itself
	// becomes (bearerSessionActor), and the person, which a cookie is and which actingPerson
	// hands back for every credential holding the `person` scope, an agent's personal token
	// among them. That agent gets the person's advice and not a session's, which is right: it
	// is acting as the person, and the advice is about what the acting writer is told. The
	// guard is on the kind rather than on "is a human" so an actor kind the server does not
	// produce today cannot silently acquire session-shaped advice.
	if actor.Kind != "session" {
		return &writeAdvice{YourOpenAsks: []adviceAsk{}, IssueStatus: status, SessionWritesSinceHuman: new(int)}
	}
	var advice *writeAdvice
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		advice, err = s.computeWriteAdvice(ctx, adviceTx, route, issueKey, actor, asks, status, appending, opensAQuestion, row)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		query := "savepoint"
		if queryErr := (*adviceQueryError)(nil); lostErr == nil && errors.As(readErr, &queryErr) {
			query = queryErr.query
		}
		s.logAdviceError(route, issueKey, query, err)
		return nil
	}
	return advice
}

func (s *server) logAdviceError(route, issueKey, query string, err error) {
	s.log().Warn("dispatch: write advice omitted", "route", route, "issue", issueKey, "query", query, "error", docs.LoggedError(err))
}

// adviceTimeoutSetting bounds each statement of a write's advice. Healthy advice queries
// complete in single-digit milliseconds; the bound keeps a future plan regression from holding the
// write's locks and a pool connection indefinitely. The claim's walk opens with the same text
// (boundClaimWalk), and xid_window_test.go's advisoryStatement finds advisory reads by it.
const adviceTimeoutSetting = "set local statement_timeout = '500ms'"

// readSavepoints numbers the savepoints readOnSavepoint opens, so that no two savepoints of a
// transaction share a name. Postgres takes a savepoint's name to mean the newest savepoint of that
// name, so under one name for all, the end of an outer read whose inner read left its savepoint
// behind would roll back and release that inner savepoint, and leave the outer one open with the
// outer read's bound in force for the rest of the write. Under a name of its own, the outer end
// acts on its own savepoint, and its rollback discards every savepoint opened after it. A number
// drawn at each call needs nothing from the caller, where a depth handed down a read's calls would
// be wrong wherever a caller passed on the outer transaction or context instead of its own.
var readSavepoints atomic.Uint64

// readOnSavepoint runs read on a savepoint of tx and then rolls the savepoint back, whatever read
// answered: each caller only reads, and the rollback undoes both the settings read made and a
// failure that aborted the savepoint. A write's advisory reads run here, so a failed read costs
// its own answer and never the write.
//
// readErr is read's own error, or the cancel the first rollback met (below); tx is usable either
// way. lostErr is set only when tx is not: the SAVEPOINT failed, which leaves nothing to roll back
// to, or the rollback failed for another reason, or failed twice. Every later statement of tx then
// fails with 25P02, until a rollback to a savepoint opened before this one.
//
// A read that bounds its statements sets the bound inside the savepoint, after the SAVEPOINT, and
// sets it back as its last statement (readUnderBound). The rollback then starts with no timer of
// the read's armed, and a rollback that completes gives back the outer transaction's own bound.
// Postgres arms a statement's timer when the statement starts, and a timer that fires after that
// statement's last interrupt check is raised on the next statement, which after the rollback
// would be one of the write's own.
//
// A read may run another on a savepoint of its own, as the advice runs its declined asks and its
// walk for who owns the status. The inner read sets no bound of its own: SET LOCAL holds across a
// savepoint opened under it, so the outer read's bound covers it. A cancel of that bound that
// Postgres raises on the inner read's rollback is spent there, by the second rollback below, and
// costs the inner read alone: the outer read still sets its bound back before its own rollback
// starts. An inner lostErr is the outer read's failure, returned as its own: nothing can run on tx
// until the outer rollback, which then starts under the outer read's bound (readUnderBound) and
// discards the inner savepoint with its own (readSavepoints).
func readOnSavepoint(ctx context.Context, tx pgx.Tx, read func(pgx.Tx) error) (readErr, lostErr error) {
	savepoint := "read_on_savepoint_" + strconv.FormatUint(readSavepoints.Add(1), 10)
	if _, err := tx.Exec(ctx, "savepoint "+savepoint); err != nil {
		return nil, err
	}
	readErr = read(tx)
	// One round trip rolls the savepoint back and releases it, so the statements after a read that
	// wrote nothing run in no subtransaction of it.
	end := "rollback to savepoint " + savepoint + "; release savepoint " + savepoint
	_, err := tx.Exec(ctx, end)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "57014" {
		// The second rollback is for one cancel: one pending when the first arrived - a
		// statement_timeout of the read's last statement that fired after that statement's last
		// interrupt check - or one that fired during it. Postgres raises a pending cancel when the
		// next command arrives, before it runs any of it, and raising it spends it (postgres.c,
		// REL_18_STABLE: ProcessInterrupts clears QueryCancelPending at line 3419 and raises the
		// timeout at 3445-3450, called from PostgresMain at 4736, right after ReadCommand). So the
		// savepoint is still in place, and the failure aborted it, which gave back the outer
		// transaction's settings: the second rollback runs under the outer bound, not the read's,
		// with that cancel spent. A second 57014 is not that cancel's, and neither is any other
		// failure.
		if readErr == nil {
			readErr = fmt.Errorf("the rollback to the read's savepoint was cancelled, so it ran again: %w", err)
		}
		_, err = tx.Exec(ctx, end)
	}
	return readErr, err
}

// readUnderBound is read under the statement_timeout that bound sets, set inside the savepoint
// readOnSavepoint runs it on and put back as read's last statement, so the rollback after it
// starts with no timer of the read's armed and gives back the outer transaction's own bound.
// A read Postgres failed is left as it is, since any statement sent now would fail with 25P02. A
// failure of read's own statement aborted this savepoint, which put the setting back (xact.c
// AbortSubTransaction, AtEOXact_GUC); an inner read's lost savepoint (readOnSavepoint) put back
// only that savepoint's, and the rollback after it runs under the bound.
func readUnderBound(ctx context.Context, bound string, read func(pgx.Tx) error) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, bound); err != nil {
			return &adviceQueryError{query: "statement_timeout", err: err}
		}
		err := read(tx)
		if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
			return err
		}
		if _, resetErr := tx.Exec(ctx, "set local statement_timeout = default"); resetErr != nil && err == nil {
			return &adviceQueryError{query: "statement_timeout_reset", err: resetErr}
		}
		return err
	}
}

// documentBlocks is what a document write's advice reports about the typed blocks in the document
// it stored: how many ask blocks it holds, and the typed block openings it holds as text.
type documentBlocks struct {
	DecisionBlocks  int              `json:"decision_blocks"`
	UnparsedOpeners *unparsedOpeners `json:"unparsed_openers,omitempty"`
}

// unparsedOpeners is the typed block openings (`:::ask{…}`) a document holds as text rather than
// as blocks, outside code: written inside a line, or escaped. A writer who
// meant a block would otherwise hear only that the document holds none (LEGION-416). A mention of
// the syntax in prose is reported too, and harmlessly: it is never refused.
type unparsedOpeners struct {
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

// editBlocks is what a document edit's advice reports about the typed blocks it wrote: how many ask
// blocks the edited document holds that the document before the edit did not
// (docs.EditOutcome.AddedAskBlocks), as the server's parser reads them, and the related-item check
// each of them got (decisionBlockChecks), omitted when the edit added none.
type editBlocks struct {
	DecisionBlocksAdded int                  `json:"decision_blocks_added"`
	DecisionBlockChecks []decisionBlockCheck `json:"decision_block_checks,omitempty"`
}

// decisionBlockCheck is one added ask block's related-item check: the block, its
// question, and the check's result.
type decisionBlockCheck struct {
	BlockID     string                    `json:"block_id"`
	Question    string                    `json:"question"`
	Suggestions *displaymodel.Suggestions `json:"suggestions"`
}

// supersededApproval is what a document write reports when the version it stored replaced the
// version a person or a plan review had approved: that approval is now stale, and nothing but a
// new approval of the new version restores it. A person's review restores the approval of a
// document that is not a plan; a plan's comes back through a plan review recorded with
// `dispatch plan-approve`, since Dispatch refuses a request for a person's approval of any plan
// (requestApproval, PLAN_APPROVED_BY_REVIEW), whoever approved it. Every write that
// supersedes an approval is reported, whatever the document is: the approval it made stale is a
// fact about that document and nothing else. The writer is the only one who can be told in time,
// and only the write that superseded the approval is told: a write on a document whose approval
// was already stale closed nothing.
//
// Whether a Legion design gate was among the things that approval held open is what DesignGates
// answers. Dispatch keeps, issue by issue, which document each gated step records (design_gates,
// PUT /api/v1/issues/{key}/design-gates and PATCH /api/v2/issues/{key}'s design_gates), and the
// list is that record read for this document, kept to the live gates: the issue is not done, and
// the row holds its tree, as the daemon that published it says or, where it said nothing, as the
// project's own list of gated steps says (supersededApprovalGates). Where nothing is left, this
// write closed no gate anyone here knows of.
type supersededApproval struct {
	// ApprovedVersion is the version that approval pinned, the one this write superseded.
	ApprovedVersion int `json:"approved_version"`
	// CarriesVersion is the version the person approved when Dispatch carried that
	// approval to ApprovedVersion, and null when the review is no carry.
	CarriesVersion *int `json:"carries_version"`
	// Version is the version this write stored.
	Version int `json:"version"`
	// ApprovedBy is who gave that approval, as its review records the actor's id.
	ApprovedBy string `json:"approved_by"`
	// DesignGates are the design gates Dispatch's record says this document is: one entry per
	// issue and step, kept to the issues that are not done whose row holds its tree.
	// Omitted when empty, and empty is also what a failed gate read leaves
	// (supersededApprovalAdvice), because an absent list and an empty one say the one thing a
	// client acts on - Dispatch names no gate here.
	DesignGates []supersededApprovalGate `json:"design_gates,omitempty"`
}

// supersededApprovalGate is one design gate the written document records: the issue whose gate
// records it and the step it records there, the pair design_gates is keyed by. The document is
// the one the advice is about, so the row names it nowhere.
type supersededApprovalGate struct {
	Issue string `json:"issue"`
	// kept for one release: steps-write-admits
	Step string `json:"step" enum:"decisions,criteria,spec"`
}

// supersededApprovalAdvice reports the approval the write of version just made stale, or nil when
// it made none, which is every write of a document nobody has approved. It runs in the write's
// read phase, where the version row and the approval carry (docs.carryApproval) are queued rather
// than written, so the carry's own review comes off the ledger (docs.Ledger.PendingReview) and
// everything else from the table: a carried approval is pinned to version itself and reports
// nothing, which is right - the gate reopens on that carry's own artifact.approved event.
//
// The read is the newest review of the document (docs.NewestReview), one entry of
// artifact_reviews_by_artifact_event_seq in docs.ReviewOrder, the order the reviews' events
// committed: artifact_reviews.created_at is its transaction's start and its id is random, so an
// approval committed while this write was open can carry an earlier pair than an older one, and
// ordering by those two alone would report a gate this write did not close. It reports only when
// that newest review approves the version right below this one: an older approval was already
// stale before this write, and a newer changes request had already closed the gate.
//
// Like every other advice query this runs on a savepoint of its own (readOnSavepoint), because a
// failed statement aborts the transaction it ran in and this must never fail the write it
// describes, and a report of its own, so a failed read costs this report and no other.
func (s *server) supersededApprovalAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
	version int,
) *supersededApproval {
	// A review this transaction queued is newer than every stored one and no read of the table
	// can see it before the write phase runs, so it answers for the newest review by itself.
	if review, queued := ledger.PendingReview(artifactID); queued {
		return supersededBy(&review, version)
	}
	var approval *supersededApproval
	var gates []supersededApprovalGate
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		if approval, err = newestReviewAsApproval(ctx, adviceTx, artifactID, version); err != nil || approval == nil {
			// A write that superseded no approval asks no question about gates, so there is no
			// gate read either: the clause the gates qualify is the one this read did not write.
			return err
		}
		gates, err = supersededApprovalGates(ctx, adviceTx, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		s.logAdviceError(route, issueKey, "superseded_approval", err)
	}
	if lostErr != nil || approval == nil {
		return nil
	}
	// The gates run on the savepoint the approval read ran on, under the same bound: one more
	// statement on a connection the write already holds. A failed or timed-out read after the
	// approval's costs the gate list alone - never the write, which commits as it always does,
	// and never the first sentence, since the approval this write superseded is true whatever
	// Dispatch holds about gates.
	if readErr == nil {
		approval.DesignGates = gates
	}
	return approval
}

// supersededApprovalGates reads Dispatch's record of which issues' design gates record this
// document (design_gates, written by PUT /api/v1/issues/{key}/design-gates and by PATCH
// /api/v2/issues/{key}'s design_gates), keeping the live rows and no others. Two things decide
// that.
//
// The issue must not be done, since the approved requirement says "A gate is live for this
// sentence while the issue holding it is not `done` in Dispatch". Nothing clears a parked
// issue's gate rows - the daemon suspends its claims and deletes none, and its boot republishes
// them for as long as it stays parked - so its rows stand until the re-admission that brings the
// tree back clears them, and the clause names them until then.
//
// The row must hold its tree, and the daemon that published it says whether it does
// (design_gates.holds): which steps a tree is gated on is the daemon's rule, and the project's
// own list (projects.gated_steps, written by PUT /api/v1/projects/{key}/gated-steps, the
// publication of the same boot that writes these rows, or by PATCH /api/v2/projects/{key}'s
// gated_steps) is not the whole of it. A root's architect may register its Verification document
// as `criteria` beside a deployment whose list names `spec` and not `criteria`, and that row holds
// the tree although the list does not name its step. A daemon also records a gate row for a step
// it does not gate - with `gates.design: off` the registration records the spec step, approves
// it, and no later event ever moves it - and that row holds nothing.
//
// A null holds is a row whose publish did not say whether it holds its tree, and the rule keeps it
// where the project's list names its step (`coalesce`), which is how every row was read before
// the daemon said. A daemon older than the column publishes no holds, so a Dispatch with the
// column reads that daemon's rows as it always read them. A Dispatch older than the column takes
// a newer daemon's publish and answers 200, dropping holds, since decodeJSON ignores a member it
// does not declare, and nothing retries the publish. Each row it took that way is null once
// Dispatch has the column, so a `criteria` row a root registered beside a deployment whose list
// names `spec` and not `criteria` is left out of this advice until the daemon publishes the set
// again, which every daemon boot does. So the operator deploys Dispatch first, or restarts the
// daemon once Dispatch has the column. For a null row, a project whose daemon has published no
// list gates nothing, and prints no clause, which is the direction this whole change takes: a
// reader told nothing asks the architect, where a reader told a gate that is not there stops
// working.
//
// The order is the issue's key and then the order a gate runs the steps in ($2,
// model.GatedStepsKnown), the order the issue read lists an issue's own gates in. A row of a step
// outside that list, the retired `decisions` step a daemon of the release before wrote, is left
// out, and a project's stored list of that step alone reads as [spec], as every read of a stored
// list does (gatedStepsWithout).
func supersededApprovalGates(ctx context.Context, q store.Queryer, artifactID string) ([]supersededApprovalGate, error) {
	rows, err := q.Query(ctx, `
		select g.issue, g.step
		from design_gates g
		join issues i on i.key = g.issue
		join projects p on p.key = i.project_key
		where g.artifact_id = $1 and i.status <> 'done'
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and coalesce(g.holds, g.step = any(p.gated_steps) or (g.step = $3 and p.gated_steps = array[$4]::text[])) -- kept for one release: check-narrowings
		order by g.issue, array_position($2::text[], g.step)
	`, artifactID, model.GatedStepsKnown,
		// kept for one release: check-narrowings
		model.GatedStepSpec, inboxsql.RetiredDecisionsStep)
	if err != nil {
		return nil, fmt.Errorf("read the design gates this document records: %w", err)
	}
	defer rows.Close()
	var gates []supersededApprovalGate
	for rows.Next() {
		var gate supersededApprovalGate
		if err := rows.Scan(&gate.Issue, &gate.Step); err != nil {
			return nil, err
		}
		gates = append(gates, gate)
	}
	return gates, rows.Err()
}

// newestReviewAsApproval is supersededApprovalAdvice's rule, over whatever queryer the caller
// holds: the document's newest review in docs.ReviewOrder, reported when it approves the version
// right below version. A document with no review at all, an approval of an older version, an
// approval of version itself (the approval carry's own review) and a changes request each report
// nothing.
func newestReviewAsApproval(ctx context.Context, q store.Queryer, artifactID string, version int) (*supersededApproval, error) {
	review, err := docs.NewestReview(ctx, q, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's newest review: %w", err)
	}
	return supersededBy(review, version), nil
}

// supersededBy is that rule over one review, whichever read answered it: the document's newest,
// reported when it approves the version right below version and nothing otherwise.
func supersededBy(review *model.ArtifactReview, version int) *supersededApproval {
	if review == nil || review.State != "approved" || review.Version != version-1 {
		return nil
	}
	return &supersededApproval{
		ApprovedVersion: review.Version,
		CarriesVersion:  review.CarriesVersion,
		Version:         version,
		ApprovedBy:      review.Actor.ID,
	}
}

// movedApprovalRequest is what a document write reports when the version it stored moved an
// open approval request of that document onto its agent's turn (docs.MoveApprovalAsk): the
// person who was asked no longer sees the request in Waiting on you, and nothing but the
// agent's own hand-back puts it back in front of them. The write is the moment that happened
// and its author the only one who can act on it, so its own answer carries the request rather
// than leaving the agent to read the ask list and notice.
//
// Issue and Project are one pair, taken from the request's first document: a document of an
// issue carries the issue, a document of a project carries the project, and no document carries
// both. They are what a reader needs to name the request's own place, which the ask id alone
// does not say.
type movedApprovalRequest struct {
	AskID     string                  `json:"ask_id"`
	Issue     string                  `json:"issue,omitempty"`
	Project   string                  `json:"project,omitempty"`
	Documents []movedApprovalDocument `json:"documents"`
}

// movedApprovalDocument is one document the moved request names: the document as the artifacts
// row has it now - its name, whether it is its owner's primary document, and the part it plays -
// with the two versions the request carries for it. RequestedVersion is the version its agent
// last handed to the human and Version the version the request names now, so the pair is what
// says this document is the one the write moved.
type movedApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Primary          bool   `json:"primary"`
	Role             string `json:"role,omitempty"`
	RequestedVersion int    `json:"requested_version"`
	Version          int    `json:"version"`
}

// movedApprovalRequestAdvice reports the open approval request the write just took back from the
// person, or nil when it took none: a document with no open request, and a request still at the
// version its agent handed over, which is what a write whose own carry answered the request
// leaves. It runs in the write's read phase, where the version row, the request's move
// (docs.MoveApprovalAsk) and the approval carry are queued and not yet written, so it reads the
// request as this transaction leaves it off the ledger (docs.Ledger.PendingApproval) and the
// stored row only where the transaction queued no write of the request at all.
//
// The rule is docs.ApprovalAwaitsHandBack, the same one the SQL approvalMoved (ask_rows.go) and
// the quiet flag of a later move (docs.MoveApprovalAsk) apply, asked here of the request as this
// write left it.
//
// Like every other advice query this runs on a savepoint of its own (readOnSavepoint), because a
// failed statement aborts the transaction it ran in and this must never fail the write it
// describes. A failure costs the report alone: the write commits as it always does, and the agent
// is left where it is today, with the request unnamed.
func (s *server) movedApprovalRequestAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
) *movedApprovalRequest {
	var moved *movedApprovalRequest
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		moved, err = readMovedApprovalRequest(ctx, adviceTx, ledger, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		s.logAdviceError(route, issueKey, "moved_approval_request", err)
		return nil
	}
	return moved
}

// readMovedApprovalRequest is movedApprovalRequestAdvice's read, on the savepoint q holds: the
// request it reports, nil where there is none to report, or the read's error.
func readMovedApprovalRequest(ctx context.Context, q pgx.Tx, ledger *docs.Ledger, artifactID string) (*movedApprovalRequest, error) {
	ask, queued := ledger.PendingApproval(artifactID)
	if !queued {
		stored, err := docs.OpenApprovalAsk(ctx, q, artifactID)
		if err != nil {
			return nil, err
		}
		if stored == nil {
			return nil, nil
		}
		ask = *stored
	}
	if ask.State != "open" || ask.Approval == nil {
		// A request this write's own carry answered is the person's no longer, so it took
		// nothing back from them.
		return nil, nil
	}
	if !docs.ApprovalAwaitsHandBack(ask.Approval.Documents) {
		// The request still waits on the person, so this write took nothing back from them.
		return nil, nil
	}
	rows, err := movedApprovalArtifacts(ctx, q, ask.Approval.Documents)
	if err != nil {
		return nil, err
	}
	moved := &movedApprovalRequest{
		AskID:     ask.ID,
		Documents: make([]movedApprovalDocument, 0, len(ask.Approval.Documents)),
	}
	// The owner is the first document's, because that is the document the request was opened on
	// and the one a hand-back command names. A document whose row this read did not return
	// leaves the request unplaced rather than placing it wrongly.
	if lead, ok := rows[ask.Approval.Documents[0].ArtifactID]; ok {
		if lead.IssueKey != nil {
			moved.Issue = *lead.IssueKey
		} else {
			moved.Project = lead.Project
		}
	}
	for _, document := range ask.Approval.Documents {
		// The request's own order, because the client's hand-back command names its first
		// document, and the request's own record for a document whose row is gone or was not
		// returned: the report never drops a document the request names.
		entry := movedApprovalDocument{
			ArtifactID:       document.ArtifactID,
			Name:             document.Name,
			RequestedVersion: document.RequestedVersion,
			Version:          document.Version,
		}
		if artifact, ok := rows[document.ArtifactID]; ok {
			entry.Name = artifact.Name
			entry.Primary = artifact.Primary
			entry.Role = documentRoleOf(artifact)
		}
		moved.Documents = append(moved.Documents, entry)
	}
	return moved, nil
}

// movedApprovalArtifacts reads the artifacts rows of every document the request names, keyed by
// id: one statement on the savepoint its caller holds, rather than one read per document, since
// a request names one document or two and either way this is a single round trip. A document
// whose row is missing is simply absent from the map, which is what the caller reports it as.
func movedApprovalArtifacts(
	ctx context.Context,
	q store.Queryer,
	documents []model.AskApprovalDocument,
) (map[string]model.Artifact, error) {
	ids := make([]string, len(documents))
	for index, document := range documents {
		ids[index] = document.ArtifactID
	}
	// The ids are compared as text, as the graph's own artifact read compares them
	// (refs.loadArtifactNodes): an approval's stored id that is not a uuid would fail the cast
	// and cost the whole report, where this read simply returns no row for it.
	rows, err := q.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where id::text = any($1::text[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	byID := make(map[string]model.Artifact, len(artifacts))
	for _, artifact := range artifacts {
		byID[artifact.ID] = artifact
	}
	return byID, nil
}

// documentWriteAdvice is the whole advice of a document write with no issue state to report: a
// project document's write, or an issue document's whose bounded issue-advice read failed. It
// carries the document half of writeAdvice - the block report its route produces, the approval
// the write superseded, and the approval request it took back from a person - so none of them
// depends on the issue advice beside it.
type documentWriteAdvice struct {
	*documentBlocks
	*editBlocks
	// SupersededApproval is the approval this write made stale; nil (omitted) when it made none.
	SupersededApproval *supersededApproval `json:"superseded_approval,omitempty"`
	// MovedApprovalRequest is the open approval request this write took back from the person it
	// waits on; nil (omitted) when it took none.
	MovedApprovalRequest *movedApprovalRequest `json:"moved_approval_request,omitempty"`
}

const (
	// unparsedOpenerExamples is how many openings the advice quotes.
	unparsedOpenerExamples = 3
	// unparsedOpenerContext is how many bytes of the text before an opening its example quotes,
	// and unparsedOpenerSpan how far past its start the example runs looking for its closing brace.
	unparsedOpenerContext = 16
	unparsedOpenerSpan    = 80
)

// typedOpening matches a typed block's opening as text: three or more colons, a name, and a brace.
var typedOpening = regexp.MustCompile(`:{3,}[A-Za-z0-9_-]+\{`)

// readDocumentBlocks reads markdown, a document's canonical markdown - the rendering a write
// stored, read back (pmdoc.ParseRendering) - for its advice, or nil when it does not read. A
// caller whose own write already read that rendering back passes the tree to documentBlocksFor
// instead, which is this parse of the same markdown.
func readDocumentBlocks(markdown string) *documentBlocks {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		slog.Warn("dispatch: ask block count failed", "error", docs.LoggedError(err))
		return nil
	}
	return documentBlocksOf(tree)
}

// documentBlocksOf reads tree, a document's canonical markdown parsed, for its advice.
func documentBlocksOf(tree *pmdoc.Node) *documentBlocks {
	blocks := &documentBlocks{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case pmdoc.TypeWaitsOnPerson(node.Type):
			blocks.DecisionBlocks++
		case node.Type == "code_block":
			// Code is text on purpose, and its children are text nodes, whose own visits read
			// nothing, so the walk moves on past it: pmdoc.Walk's false stops the whole
			// traversal, which would leave every block after the code uncounted.
			return true
		}
		blocks.readOpenersAsText(node)
		return true
	})
	return blocks
}

// documentBlocksFor reads, for its advice, the document a write just stored. readBack is the
// rendering that write stored, read back by its own parse (docs' Ledger.ReadBackOf): the blocks
// are read from that tree rather than from a second parse of the same markdown, and markdown is
// parsed here when the write left none.
func documentBlocksFor(readBack *pmdoc.Node, markdown string) *documentBlocks {
	if readBack != nil {
		return documentBlocksOf(readBack)
	}
	return readDocumentBlocks(markdown)
}

// readOpenersAsText records the typed block openings in node's own text: its text children outside
// inline code, read as runs that any other inline node ends.
func (blocks *documentBlocks) readOpenersAsText(node *pmdoc.Node) {
	var run strings.Builder
	flush := func() {
		text := run.String()
		run.Reset()
		for _, match := range typedOpening.FindAllStringIndex(text, -1) {
			if blocks.UnparsedOpeners == nil {
				blocks.UnparsedOpeners = &unparsedOpeners{Examples: []string{}}
			}
			blocks.UnparsedOpeners.Count++
			if len(blocks.UnparsedOpeners.Examples) < unparsedOpenerExamples {
				blocks.UnparsedOpeners.Examples = append(blocks.UnparsedOpeners.Examples, openerExample(text, match[0], match[1]))
			}
		}
	}
	for _, child := range node.Children {
		if child.Type == "text" && !slices.ContainsFunc(child.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "inlineCode" }) {
			run.WriteString(child.Text)
			continue
		}
		flush()
	}
	flush()
}

// openerExample quotes the opening text[start:end] with a little of the text before it and the
// rest of its attributes, up to its closing brace within unparsedOpenerSpan bytes, on rune
// boundaries.
func openerExample(text string, start, end int) string {
	from := max(0, start-unparsedOpenerContext)
	for from > 0 && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(len(text), max(end, start+unparsedOpenerSpan))
	if brace := strings.IndexByte(text[end:to], '}'); brace >= 0 {
		to = end + brace + 1
	}
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	example := text[from:to]
	if from > 0 {
		example = "…" + example
	}
	return example
}

// advisedResponse keeps advice on the HTTP response: the underlying models are also event
// payloads, where response-only guidance must not appear.
type advisedResponse struct {
	payload any
	advice  any
}

func (response advisedResponse) MarshalJSON() ([]byte, error) {
	payload, err := json.Marshal(response.payload)
	if err != nil {
		return nil, err
	}
	if len(payload) < 2 || payload[0] != '{' || payload[len(payload)-1] != '}' {
		return nil, fmt.Errorf("write advice payload must be a JSON object")
	}
	advice, err := json.Marshal(response.advice)
	if err != nil {
		return nil, err
	}
	key := `"advice":`
	if len(payload) > 2 {
		key = "," + key
	}
	return slices.Concat(payload[:len(payload)-1], []byte(key), advice, []byte("}")), nil
}

func withAdvice(payload any, advice *writeAdvice) any {
	if advice == nil {
		return payload
	}
	return advisedResponse{payload: payload, advice: advice}
}

// withRawAdvice wraps payload with whatever advice shape the caller already decided is worth
// sending, with no nil-check (contrast withAdvice, which treats a nil *writeAdvice as "send
// nothing). Two kinds of shape ride it: a document write's block report (*documentBlocks/*editBlocks,
// when a project document has no issue state to report, or an issue document's bounded
// issue-advice query failed), and suggestionsOnlyAdvice (withSuggestions): an ask on an unlinked
// project document, or an issue or ask write whose write advice failed.
func withRawAdvice(payload any, advice any) any {
	return advisedResponse{payload: payload, advice: advice}
}
