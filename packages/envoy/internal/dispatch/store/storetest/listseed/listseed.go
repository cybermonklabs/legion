// Package listseed writes the corpus Dispatch's list pages are measured on (dispatch://INFRA-7293):
// a roster of sessions with their events and asks, people with marks of every kind
// and direct threads to sessions, an issue with many comments and events, and a document with many
// comments. The api package's page tests (list_pages_test.go) seed one template with TestSizes and
// clone it for each test, and the load test's seed of the stack (`loadgen seed-lists`) calls the
// same body on its own pool.
//
// It writes by SQL alone, in the shapes the server's own writers write those rows, and through no
// Go writer of the server, so every value a trigger keeps from these rows is the value the trigger
// kept, as on a deployment. The roster row is written with the very statement the server stores a
// listener answer with (storeRouteRosterQuery). It imports nothing of the server but the session
// type that row holds, so a copy of it builds in a tree older than the kept values, such as the
// base a negative control runs on.
//
// It writes many rows through set-based inserts (insert ... select from generate_series), which
// run each table's row triggers as a deployment's writes run them, and it vacuums nothing: a
// caller that reads plans over the corpus runs `vacuum (analyze)` once it is written, so an
// index-only scan's heap fetches are only those of rows written after it.
package listseed

import (
	"context"
	"crypto/md5"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

// DB is what Seed writes through: a store's pool (store.Pool), a plain pgx pool and a connection are
// each one.
type DB interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

const (
	// ListsProject holds the issue and the document with many comments, and the document the
	// issue's anchored comments name, so a load mix names them by fixed keys.
	ListsProject = "LS"
	// SecondProject holds the issues and documents the people's marks name, the asks' second
	// pair of issues and document, and the sessions' events.
	SecondProject = "LT"
	// BigIssue is the issue with Sizes.IssueComments comments and Sizes.IssueEvents events.
	BigIssue = ListsProject + "-1"
	// Author is the person who wrote the issues, the documents and the comments no session wrote.
	Author = "lists-author"
	// Answerer is the person who answered and resolved the asks.
	Answerer = "person-4"
	// AskingPerson wrote every tenth ask, so the asks are not all sessions'.
	AskingPerson = "person-3"
)

// Epoch is the time every written time but the roster's counts from. The roster's last_seen and
// sent_at are the database's clock at the seed, since the server judges the stored roster fresh by
// that clock.
var Epoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

const rosterTTL = 10 * 365 * 24 * time.Hour

// Person is what one person of the corpus holds: Threads direct threads, round robin over the
// first ThreadSessions sessions of the roster, and the stored marks of each kind but the agent
// kind, whose marks are the threads' sessions (read marks, Clears, pins and unread replies).
type Person struct {
	Threads        int
	ThreadSessions int
	IssueMarks     int
	DocumentMarks  int
	ThreadMarks    int
	MessageMarks   int
	AskMarks       int
}

// Sizes is every count the corpus is written to. People are person-0, person-1 and on, in order.
type Sizes struct {
	Sessions         int
	SessionEvents    int
	Asks             int
	IssueComments    int
	IssueEvents      int
	DocumentComments int
	People           []Person
}

// TestSizes are the sizes the api package's page tests seed: 22,890 sessions;
// person-0 with 10,000 issue marks and 1,000 of each other stored kind, and 10,000 threads to 10
// sessions; person-1 with 10,000 threads to 10,000 sessions; person-2 with 10 threads to the same
// 10 sessions as person-0; four more people with a little of everything; an issue with 10,000
// comments and 10,000 events, and a document with 10,000 comments.
func TestSizes() Sizes {
	few := Person{Threads: 20, ThreadSessions: 10, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20}
	return Sizes{
		Sessions:         22890,
		SessionEvents:    15260,
		Asks:             2000,
		IssueComments:    10000,
		IssueEvents:      10000,
		DocumentComments: 10000,
		People: []Person{
			{Threads: 10000, ThreadSessions: 10, IssueMarks: 10000, DocumentMarks: 1000, ThreadMarks: 1000, MessageMarks: 1000, AskMarks: 1000},
			{Threads: 10000, ThreadSessions: 10000, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20},
			{Threads: 10, ThreadSessions: 10, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20},
			few, few, few, few,
		},
	}
}

// Corpus names every row Seed wrote, so a test reads by id and never by a search.
type Corpus struct {
	Sizes            Sizes
	Sessions         []envoy.Session
	RosterSentAt     time.Time
	AnchorDocument   string
	BigDocument      string
	OpenIssues       []string
	ClosedIssues     []string
	AskDocuments     []string
	Asks             []string
	IssueAsk         string
	DocumentAsk      string
	IssueComments    []string
	DocumentComments []string
	MarkIssues       []string
	MarkDocuments    []string
	People           []PersonCorpus
}

// PersonCorpus is what Seed wrote for one person.
type PersonCorpus struct {
	Login         string
	Sessions      []string
	Roots         []string
	Replies       []string
	IssueMarks    []string
	DocumentMarks []string
	ThreadMarks   []string
	MessageMarks  []string
	AskMarks      []string
}

// Login is the n'th person's login.
func Login(n int) string { return "person-" + strconv.Itoa(n) }

// SessionID is the id of the roster's i'th session.
func SessionID(i int) string { return fmt.Sprintf("ses-list-%05d", i) }

const idPrefix = "listseed/"

// ID is the id the seed gives row n of kind: md5("listseed/<kind>/<n>") read as a uuid, which is
// what the statements below write as md5('listseed/' || kind || '/' || n)::uuid.
func ID(kind string, n int) string {
	return uuid.UUID(md5.Sum([]byte(idPrefix + kind + "/" + strconv.Itoa(n)))).String()
}

func rootComment(n int) bool { return n%10 != 5 && n%25 != 0 }

func (s Sizes) check() error {
	if s.Sessions < 1 || s.Asks < 5 || s.IssueComments < 1 || s.DocumentComments < 1 {
		return fmt.Errorf("listseed: sizes %+v: at least one session, five asks (one for each owner) and one comment on each list", s)
	}
	roots := 0
	for n := 1; n <= s.IssueComments; n++ {
		if rootComment(n) {
			roots++
		}
	}
	for index, person := range s.People {
		switch {
		case person.Threads > 0 && (person.ThreadSessions < 1 || person.ThreadSessions > s.Sessions):
			return fmt.Errorf("listseed: %s's threads go to %d sessions of a roster of %d", Login(index), person.ThreadSessions, s.Sessions)
		case person.MessageMarks > person.Threads:
			return fmt.Errorf("listseed: %s dismisses %d threads of %d", Login(index), person.MessageMarks, person.Threads)
		case person.ThreadMarks > roots:
			return fmt.Errorf("listseed: %s marks %d threads of the %d root comments", Login(index), person.ThreadMarks, roots)
		case person.AskMarks > s.Asks:
			return fmt.Errorf("listseed: %s snoozes %d asks of %d", Login(index), person.AskMarks, s.Asks)
		}
	}
	return nil
}

// Seed writes the corpus sizes describes on a migrated Dispatch database that holds no row of the
// projects LS and LT (ListsProject and SecondProject), whatever else it holds, and answers what
// it wrote. It writes each part in a statement of its own, so a failure names the part, and each
// in a transaction of its own whose statement_timeout is off, transaction-local, as
// storetest.WithoutStatementTimeout sets it: a part is a write of a size no production write is,
// which the role's default statement_timeout (store.RoleStatementTimeout) would cut on a busy
// machine. Each quoted source comment commits with its block so a live block indexer cannot
// write that block between them.
func Seed(ctx context.Context, db DB, sizes Sizes) (Corpus, error) {
	if err := sizes.check(); err != nil {
		return Corpus{}, err
	}
	db = unboundedWrites{db}
	var now time.Time
	if err := db.QueryRow(ctx, databaseClockStatement).Scan(&now); err != nil {
		return Corpus{}, fmt.Errorf("listseed: read the database's clock: %w", err)
	}
	corpus := Corpus{
		Sizes:          sizes,
		RosterSentAt:   now,
		AnchorDocument: ID("anchor-document", 1),
		BigDocument:    ID("document", 1),
		OpenIssues:     []string{ListsProject + "-2", SecondProject + "-1"},
		ClosedIssues:   []string{ListsProject + "-3", SecondProject + "-2"},
		AskDocuments:   []string{ID("document", 1), ID("document", 2)},
		IssueAsk:       ID("issue-ask", 1),
		DocumentAsk:    ID("document-ask", 1),
	}
	sessionIDs := make([]string, sizes.Sessions)
	corpus.Sessions = make([]envoy.Session, sizes.Sessions)
	for i := range sizes.Sessions {
		sessionIDs[i] = SessionID(i)
		corpus.Sessions[i] = rosterSession(i, sizes.Sessions, now.UnixMilli())
	}
	markIssues, markDocuments := 0, 0
	for _, person := range sizes.People {
		markIssues, markDocuments = max(markIssues, person.IssueMarks), max(markDocuments, person.DocumentMarks)
	}
	for n := 1; n <= markIssues; n++ {
		corpus.MarkIssues = append(corpus.MarkIssues, markIssueKey(n))
	}
	for n := 1; n <= markDocuments; n++ {
		corpus.MarkDocuments = append(corpus.MarkDocuments, ID("mark-document", n))
	}
	for k := range sizes.Asks {
		corpus.Asks = append(corpus.Asks, ID("ask", k))
	}
	for n := 1; n <= sizes.IssueComments; n++ {
		corpus.IssueComments = append(corpus.IssueComments, ID("issue-comment", n))
	}
	for n := 1; n <= sizes.DocumentComments; n++ {
		corpus.DocumentComments = append(corpus.DocumentComments, ID("document-comment", n))
	}

	threadAsker := sessionIDs[1%len(sessionIDs)]
	asks := append(append([]string(nil), corpus.Asks...), corpus.IssueAsk, corpus.DocumentAsk)
	steps := []struct {
		what      string
		statement string
		arguments []any
	}{
		{"the projects", projectsStatement, []any{markIssues}},
		{"the issues", issuesStatement, []any{Epoch, markIssues}},
		{"the documents", documentsStatement, []any{corpus.AnchorDocument, corpus.BigDocument, ID("document", 2), Epoch, markDocuments}},
		{"the documents' versions", documentVersionsStatement, []any{corpus.AnchorDocument, corpus.BigDocument, ID("document", 2), Epoch}},
		{"the asks", asksStatement, []any{sessionIDs, sizes.Asks, Epoch, corpus.AskDocuments}},
		{"the asks the comment threads are in", threadAsksStatement, []any{corpus.IssueAsk, corpus.DocumentAsk, threadAsker, Epoch, corpus.BigDocument}},
		{"the asks' ask.opened events", askOpenedEventsStatement, []any{asks}},
		{"the ask.opened events' own ids", askOpenedIdentityStatement, []any{asks}},
		{"the issue's comments", issueCommentsStatement, []any{sessionIDs, corpus.AnchorDocument, corpus.IssueAsk, Epoch, sizes.IssueComments, corpus.IssueComments[0]}},
		{"the document's comments", documentCommentsStatement, []any{sessionIDs, corpus.BigDocument, corpus.DocumentAsk, Epoch, sizes.DocumentComments, corpus.DocumentComments[0]}},
		{"the issue's events", issueEventsStatement, []any{sessionIDs, Epoch, sizes.IssueEvents}},
		{"the sessions' events", sessionEventsStatement, []any{sessionIDs, Epoch, sizes.SessionEvents}},
		{"the owners' event counters", settleCountersStatement, nil},
	}
	for _, step := range steps {
		if _, err := db.Exec(ctx, step.statement, step.arguments...); err != nil {
			return Corpus{}, fmt.Errorf("listseed: write %s: %w", step.what, err)
		}
	}
	for index, person := range sizes.People {
		written, err := seedPerson(ctx, db, index, person, sessionIDs, sizes.IssueComments)
		if err != nil {
			return Corpus{}, err
		}
		corpus.People = append(corpus.People, written)
	}
	roster, err := json.Marshal(corpus.Sessions)
	if err != nil {
		return Corpus{}, fmt.Errorf("listseed: encode the roster: %w", err)
	}
	var stored bool
	if err := unbounded(ctx, db, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, StoreRosterStatement,
			true, roster, now, rosterTTL.Seconds(), rosterTTL.Seconds(), "", "").Scan(&stored)
	}); err != nil {
		return Corpus{}, fmt.Errorf("listseed: store the roster: %w", err)
	}
	return corpus, nil
}

type unboundedWrites struct{ DB }

func (w unboundedWrites) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := unbounded(ctx, w.DB, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, sql, arguments...)
		return err
	})
	return tag, err
}

func unbounded(ctx context.Context, db DB, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, disableStatementTimeoutStatement); err != nil {
			return fmt.Errorf("turn the statement_timeout off: %w", err)
		}
		return write(tx)
	})
}

func rosterSession(i, n int, newest int64) envoy.Session {
	session := envoy.Session{
		SessionID:    SessionID(i),
		Title:        "Worker " + strconv.Itoa(i),
		Dir:          "/work/" + SessionID(i),
		MachineID:    "machine-" + strconv.Itoa(i%20),
		Roles:        []string{},
		Capabilities: []string{},
		LastSeen:     newest - int64((i*7919)%n/2)*1000,
		State:        envoy.StateLive,
	}
	if i%3 != 0 {
		session.Host = "host-" + strconv.Itoa(i%7)
	}
	if i%10 == 9 {
		session.State = envoy.StateUnresponsive
	}
	if i%4 == 0 {
		session.TmuxPlace = &listenerwire.TmuxPlace{
			Socket: "/tmp/tmux-1000/default", ServerPID: strconv.Itoa(4000 + i%20), SessionName: "legion",
			WindowID: "@" + strconv.Itoa(i), WindowIndex: i % 9, WindowName: SessionID(i),
			PaneID: "%" + strconv.Itoa(i), PaneIndex: i % 3, Layout: "a1b2,180x44,0,0," + strconv.Itoa(i), Zoomed: i%8 == 0,
		}
	}
	if i < 40 {
		session.Roles = []string{"role-" + strconv.Itoa(i)}
	}
	if i%2 == 0 {
		session.Capabilities = []string{"btw"}
	}
	return session
}

func markIssueKey(n int) string { return SecondProject + "-" + strconv.Itoa(n+2) }

func seedPerson(ctx context.Context, db DB, index int, person Person, sessionIDs []string, comments int) (PersonCorpus, error) {
	login := Login(index)
	prefix := login + "/"
	written := PersonCorpus{Login: login}
	if person.Threads > 0 {
		written.Sessions = sessionIDs[:person.ThreadSessions]
	}
	for i := range person.Threads {
		written.Roots = append(written.Roots, ID(prefix+"root", i))
		written.Replies = append(written.Replies, ID(prefix+"answer", i))
		if i%2 == 0 {
			written.Replies = append(written.Replies, ID(prefix+"answer-again", i))
		}
		if i%3 == 0 {
			written.Replies = append(written.Replies, ID(prefix+"own-reply", i))
		}
	}
	written.MessageMarks = written.Roots[:person.MessageMarks]
	for n := 1; n <= person.IssueMarks; n++ {
		written.IssueMarks = append(written.IssueMarks, markIssueKey(n))
	}
	for n := 1; n <= person.DocumentMarks; n++ {
		written.DocumentMarks = append(written.DocumentMarks, ID("mark-document", n))
	}
	for n := 1; len(written.ThreadMarks) < person.ThreadMarks && n <= comments; n++ {
		if rootComment(n) {
			written.ThreadMarks = append(written.ThreadMarks, ID("issue-comment", n))
		}
	}
	for k := range person.AskMarks {
		written.AskMarks = append(written.AskMarks, ID("ask", k))
	}
	sessions := written.Sessions
	steps := []struct {
		what      string
		statement string
		arguments []any
	}{
		{"direct messages", rootsStatement, []any{idPrefix + prefix, login, sessions, person.Threads, Epoch}},
		{"sessions' answers", answersStatement, []any{idPrefix + prefix, sessions, person.Threads, Epoch}},
		{"sessions' answers to their answers", answersAgainStatement, []any{idPrefix + prefix, sessions, person.Threads, Epoch}},
		{"own replies", ownRepliesStatement, []any{idPrefix + prefix, login, sessions, person.Threads, Epoch}},
		{"read marks", readMarksStatement, []any{login, sessions, person.Threads, Epoch}},
		{"Clears", clearsStatement, []any{login, sessions, person.Threads, Epoch}},
		{"pins", pinsStatement, []any{login, sessions, Epoch}},
		{"replies read by id", repliesReadStatement, []any{idPrefix + prefix, login, sessions, person.Threads}},
		{"message marks", messageMarksStatement, []any{idPrefix + prefix, login, person.MessageMarks, Epoch}},
		{"issue marks", issueMarksStatement, []any{login, person.IssueMarks}},
		{"document marks", documentMarksStatement, []any{login, person.DocumentMarks, Epoch}},
		{"thread marks", threadMarksStatement, []any{login, comments, person.ThreadMarks, Epoch}},
		{"ask marks", askMarksStatement, []any{login, person.AskMarks, Epoch}},
	}
	for _, step := range steps {
		if _, err := db.Exec(ctx, step.statement, step.arguments...); err != nil {
			return PersonCorpus{}, fmt.Errorf("listseed: write %s's %s: %w", login, step.what, err)
		}
	}
	return written, nil
}

//go:embed database_clock.sql
var databaseClockStatement string

//go:embed disable_statement_timeout.sql
var disableStatementTimeoutStatement string

//go:embed projects.sql
var projectsStatement string

//go:embed issues.sql
var issuesStatement string

//go:embed documents.sql
var documentsStatement string

//go:embed document_versions.sql
var documentVersionsStatement string

//go:embed asks.sql
var asksStatement string

//go:embed thread_asks.sql
var threadAsksStatement string

//go:embed ask_opened_events.sql
var askOpenedEventsStatement string

//go:embed ask_opened_identity.sql
var askOpenedIdentityStatement string

//go:embed issue_comments.sql
var issueCommentsStatement string

//go:embed document_comments.sql
var documentCommentsStatement string

//go:embed issue_events.sql
var issueEventsStatement string

//go:embed session_events.sql
var sessionEventsStatement string

//go:embed settle_counters.sql
var settleCountersStatement string

//go:embed roots.sql
var rootsStatement string

//go:embed answers.sql
var answersStatement string

//go:embed answers_again.sql
var answersAgainStatement string

//go:embed own_replies.sql
var ownRepliesStatement string

//go:embed read_marks.sql
var readMarksStatement string

//go:embed clears.sql
var clearsStatement string

//go:embed pins.sql
var pinsStatement string

//go:embed replies_read.sql
var repliesReadStatement string

//go:embed message_marks.sql
var messageMarksStatement string

//go:embed issue_marks.sql
var issueMarksStatement string

//go:embed document_marks.sql
var documentMarksStatement string

//go:embed thread_marks.sql
var threadMarksStatement string

//go:embed ask_marks.sql
var askMarksStatement string

// StoreRosterStatement is the statement the server stores a listener answer with
// (storeRouteRosterQuery, internal/dispatch/api/issue_route_status.go), word for word, so the
// roster row is written as every build writes it and a trigger on it fires as it fires there. It
// is a copy, not an import of the server, so this package builds in a tree older than the kept
// values; internal/dispatch/api's TestTheListSeedStoresItsRosterWithTheStatementTheServerDoes
// holds the two equal.
const StoreRosterStatement = `
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at
	where route_roster.sent_at < excluded.sent_at
	  and (excluded.answered or not route_roster.answered or route_roster.expires_at <= now())
	returning true`
