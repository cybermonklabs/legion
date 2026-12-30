// Package listseed writes the corpus Dispatch's list pages are measured on (dispatch://INFRA-7293,
// plan task 1): a roster of sessions with their events and asks, people with marks of every kind
// and direct threads to sessions, an issue with many comments and events, and a document with many
// comments. The api package's page tests (list_pages_test.go) seed one template with TestSizes and
// clone it for each test, and the load test's seed of the stack (`loadgen seed-lists`) calls the
// same body on its own pool.
//
// It writes by SQL alone, in the shapes the server's own writers write those rows, and through no
// Go writer of the server, so every value a trigger keeps from these rows is the value the trigger
// kept, as on a deployment. The one exception is a document's version: the module reads and writes
// a version's text only through internal/dispatch/versions, so the seed writes each version, with
// its form row, by that package's insert (versions.Insert), and seeds only a database that has the
// version form's migrations. The roster row is written with the statement the server stores a
// listener answer with (storeRouteRosterQuery), without that statement's rule for an answer the
// listener failed to give, which the seed never writes.
//
// It writes many rows through set-based inserts (insert ... select from generate_series), which
// run each table's row triggers as a deployment's writes run them, and it vacuums nothing: a
// caller that reads plans over the corpus runs `vacuum (analyze)` once it is written, so an
// index-only scan's heap fetches are only those of rows written after it.
package listseed

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// TestSizes are the sizes the api package's page tests seed (plan task 1): 22,890 sessions;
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
	sum := md5.Sum([]byte(idPrefix + kind + "/" + strconv.Itoa(n)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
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
	if err := db.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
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
	versionSteps, err := documentVersionSteps([]documentName{
		{corpus.AnchorDocument, anchorsDocument}, {corpus.BigDocument, bigDocument}, {ID("document", 2), asksDocument},
	})
	if err != nil {
		return Corpus{}, err
	}
	steps := slices.Concat([]seedStep{
		{"the projects", projectsStatement, []any{markIssues}},
		{"the issues", issuesStatement, []any{Epoch, markIssues}},
		{"the documents", documentsStatement, []any{corpus.AnchorDocument, corpus.BigDocument, ID("document", 2), Epoch, markDocuments}},
	}, versionSteps, []seedStep{
		{"the asks", asksStatement, []any{sessionIDs, sizes.Asks, Epoch, corpus.AskDocuments}},
		{"the asks the comment threads are in", threadAsksStatement, []any{corpus.IssueAsk, corpus.DocumentAsk, threadAsker, Epoch, corpus.BigDocument}},
		{"the asks' ask.opened events", askOpenedEventsStatement, []any{asks}},
		{"the ask.opened events' own ids", askOpenedIdentityStatement, []any{asks}},
		{"the issue's comments", issueCommentsStatement, []any{sessionIDs, corpus.AnchorDocument, corpus.IssueAsk, Epoch, sizes.IssueComments, corpus.IssueComments[0]}},
		{"the document's comments", documentCommentsStatement, []any{sessionIDs, corpus.BigDocument, corpus.DocumentAsk, Epoch, sizes.DocumentComments, corpus.DocumentComments[0]}},
		{"the issue's events", issueEventsStatement, []any{sessionIDs, Epoch, sizes.IssueEvents}},
		{"the sessions' events", sessionEventsStatement, []any{sessionIDs, Epoch, sizes.SessionEvents}},
		{"the owners' event counters", settleCountersStatement, nil},
	})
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
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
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

const projectsStatement = `
	insert into projects (key, name, default_assignee, next_number)
	values ('` + ListsProject + `', 'Lists', '` + Author + `', 4),
	       ('` + SecondProject + `', 'Lists two', '` + Author + `', $1::int + 3)`

const issuesStatement = `
	insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, closed_at, rank)
	select project || '-' || number, project, number, title, status,
	       '{"kind":"user","id":"` + Author + `"}'::jsonb, $1::timestamptz, $1::timestamptz,
	       case when status = 'done' then $1::timestamptz + interval '1 day' end,
	       'r' || lpad(number::text, 6, '0')
	from (values ('` + ListsProject + `', 1, 'The issue with many comments', 'todo'),
	             ('` + ListsProject + `', 2, 'An open issue with asks', 'todo'),
	             ('` + ListsProject + `', 3, 'A closed issue with asks', 'done'),
	             ('` + SecondProject + `', 1, 'Another open issue with asks', 'todo'),
	             ('` + SecondProject + `', 2, 'Another closed issue with asks', 'done')) fixed (project, number, title, status)
	union all
	select '` + SecondProject + `-' || (n + 2), '` + SecondProject + `', n + 2, 'Marked issue ' || n, 'triage',
	       '{"kind":"user","id":"` + Author + `"}'::jsonb, $1::timestamptz + n * interval '1 second', $1::timestamptz + n * interval '1 second',
	       null, 'r' || lpad((n + 2)::text, 6, '0')
	from generate_series(1, $2::int) n`

const (
	anchorsDocument = "anchors.md"
	bigDocument     = "big-document.md"
	asksDocument    = "asks.md"
)

const documentsStatement = `
	insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
	values ($1::uuid, '` + BigIssue + `', '` + ListsProject + `', 'anchors', '` + anchorsDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz),
	       ($2::uuid, null, '` + ListsProject + `', 'big-document', '` + bigDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz),
	       ($3::uuid, null, '` + SecondProject + `', 'asks', '` + asksDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz)
	union all
	select md5('` + idPrefix + `mark-document/' || n)::uuid, null, '` + SecondProject + `', 'mark-' || n, 'mark-' || n || '.md', 'doc',
	       '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz + n * interval '1 second'
	from generate_series(1, $5::int) n`

type documentName struct{ id, name string }

type seedStep struct {
	what      string
	statement string
	arguments []any
}

func documentVersionSteps(documents []documentName) ([]seedStep, error) {
	steps := make([]seedStep, 0, len(documents))
	for _, document := range documents {
		markdown := "# " + document.name
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			return nil, fmt.Errorf("listseed: parse the text of %s's version: %w", document.name, err)
		}
		statement, arguments, err := versions.Insert(versions.InsertParams{
			Columns:       "artifact_id, number, authors, created_at",
			Values:        `$1::uuid, 1, '[{"kind":"user","id":"` + Author + `"}]'::jsonb, $2::timestamptz`,
			Args:          []any{document.id, Epoch},
			Markdown:      markdown,
			SchemaVersion: pmdoc.DocumentSince(tree),
		})
		if err != nil {
			return nil, fmt.Errorf("listseed: the insert of %s's version: %w", document.name, err)
		}
		steps = append(steps, seedStep{"the version of " + document.name, statement, arguments})
	}
	return steps, nil
}

const asksStatement = `
	insert into asks (id, issue_key, artifact_id, author, question, state, answer, resolution, created_at)
	select md5('` + idPrefix + `ask/' || k)::uuid,
	       case k % 5 when 0 then '` + ListsProject + `-2' when 1 then '` + SecondProject + `-1'
	                  when 2 then '` + ListsProject + `-3' when 3 then '` + SecondProject + `-2' end,
	       case when k % 5 = 4 then (($4::text[])[(k / 5) % 2 + 1])::uuid end,
	       case when k % 10 = 9 then '{"kind":"user","id":"` + AskingPerson + `"}'::jsonb
	            else jsonb_build_object('kind', 'session', 'id', ($1::text[])[((k / 2) * 11 + 1) % cardinality($1::text[]) + 1]) end,
	       'Question ' || k,
	       case (k / 5) % 4 when 0 then 'open' when 1 then 'answered' else 'resolved' end,
	       case when (k / 5) % 4 = 1 then jsonb_build_object('user', '` + Answerer + `', 'selected', '[]'::jsonb,
	            'text', 'Yes.', 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour') end,
	       case (k / 5) % 4
	            when 2 then jsonb_build_object('kind', 'resolved', 'reason', 'Settled.',
	                 'actor', '{"kind":"user","id":"` + Answerer + `"}'::jsonb, 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour')
	            when 3 then jsonb_build_object('kind', 'withdrawn', 'reason', '',
	                 'actor', '{"kind":"user","id":"` + Author + `"}'::jsonb, 'at', $3::timestamptz + k * interval '1 minute' + interval '1 hour') end,
	       $3::timestamptz + k * interval '1 minute'
	from generate_series(0, $2::int - 1) k`

const threadAsksStatement = `
	insert into asks (id, issue_key, artifact_id, author, question, created_at)
	values ($1::uuid, '` + BigIssue + `', null, jsonb_build_object('kind', 'session', 'id', $3::text), 'Which way for the issue?', $4::timestamptz),
	       ($2::uuid, null, $5::uuid, jsonb_build_object('kind', 'session', 'id', $3::text),
	        'Which way for the document?', $4::timestamptz)`

const askOpenedEventsStatement = `
	insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at, created_at)
	select a.issue_key, a.artifact_id,
	       row_number() over (partition by a.issue_key, a.artifact_id order by a.created_at, a.id),
	       'ask.opened', a.author,
	       jsonb_build_object(
	           'id', a.id::text, 'issue_key', a.issue_key, 'artifact_id', a.artifact_id::text,
	           'block_id', a.block_id, 'author', a.author, 'kind', a.kind, 'question', a.question,
	           'options', a.options, 'multiple', a.multiple, 'urgency', a.urgency, 'anchor', a.anchor,
	           'state', 'open', 'answer', null,
	           'created_at', to_char(a.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS')
	                         || rtrim(rtrim(to_char(a.created_at at time zone 'UTC', '.US'), '0'), '.') || 'Z',
	           'edited_at', null, 'asked_of', null, 'asked_of_by', null, 'asked_of_at', null,
	           'thread_logins', (select coalesce(array_agg(t.login order by t.login), '{}')
	                             from user_threads t where t.thread_id = a.id)),
	       false, a.created_at, a.created_at
	from asks a
	where a.id = any($1::uuid[])
	order by a.created_at, a.id`

const askOpenedIdentityStatement = `
	update events set payload = jsonb_set(payload, '{opened_event_id}', to_jsonb(id))
	where type = 'ask.opened' and payload->>'id' = any($1::text[]) and not payload ? 'opened_event_id'`

const (
	issueCommentsStatement = `
	with seeded_comments as (
	insert into comments (id, issue_key, author, body, anchor, reply_to, ask_id, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, deleted_at, deleted_by)
	select md5('` + idPrefix + `issue-comment/' || n)::uuid, '` + BigIssue + `',` + commentAuthor + `,
	       'Comment ' || n || ' on the issue.',
	       case when n % 25 <> 0 and n % 4 <> 0 and n % 10 <> 5 then jsonb_build_object('artifact_id', $2::text, 'quote', 'line ' || n) end,
	       case when n in (5005, 5015) then md5('` + idPrefix + `issue-comment/1')::uuid
	            when n % 10 = 5 then md5('` + idPrefix + `issue-comment/' || (n - 1))::uuid end,
	       case when n % 25 = 0 then $3::uuid end,
	       case when n = 5015 then 'comment/' || md5('` + idPrefix + `issue-comment/1')::uuid::text || '#b1' end,
	       case when n = 5015 then 'Comment 1 on the issue.' end,
	       case when n = 5015 then 0 end,` + commentTimes + `
	from generate_series(1, $5::int) n
	returning id, body
	)
	insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
	select c.id, 'b1', 'comment/' || c.id::text || '#b1', 0, 'paragraph', encode(sha256(convert_to(c.body, 'UTF8')), 'hex'),
	       c.body, $4::timestamptz, $4::timestamptz, 1, $4::timestamptz
	from seeded_comments c where c.id = $6::uuid`
	documentCommentsStatement = `
	with seeded_comments as (
	insert into comments (id, artifact_id, author, body, reply_to, ask_id, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, deleted_at, deleted_by)
	select md5('` + idPrefix + `document-comment/' || n)::uuid, $2::uuid,` + commentAuthor + `,
	       'Comment ' || n || ' on the document.',
	       case when n = 5005 then md5('` + idPrefix + `document-comment/1')::uuid
	            when n % 10 = 5 then md5('` + idPrefix + `document-comment/' || (n - 1))::uuid end,
	       case when n % 25 = 0 then $3::uuid end,
	       case when n = 5005 then 'comment/' || md5('` + idPrefix + `document-comment/1')::uuid::text || '#b1' end,
	       case when n = 5005 then 'Comment 1 on the document.' end,
	       case when n = 5005 then 0 end,` + commentTimes + `
	from generate_series(1, $5::int) n
	returning id, body
	)
	insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
	select c.id, 'b1', 'comment/' || c.id::text || '#b1', 0, 'paragraph', encode(sha256(convert_to(c.body, 'UTF8')), 'hex'),
	       c.body, $4::timestamptz, $4::timestamptz, 1, $4::timestamptz
	from seeded_comments c where c.id = $6::uuid`
	commentAuthor = `
	       case when n % 3 = 0 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[n % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"` + Author + `"}'::jsonb end`
	commentTimes = `
	       $4::timestamptz + (n - case when n % 50 = 2 then 1 else 0 end) * interval '1 second',
	       case when n % 20 = 7 then $4::timestamptz + n * interval '1 second' + interval '1 hour' end,
	       case when n % 20 = 7 then '{"kind":"user","id":"` + Author + `"}'::jsonb end`
)

const eventTypes = `array['child.added', 'child.status', 'comment.resolved', 'message.accepted', 'artifact.version.created']`

const issueEventsStatement = `
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select '` + BigIssue + `', earlier.top + s, (` + eventTypes + `)[(s - 1) % 5 + 1],
	       case when (s - 1) % 5 < 3 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[s % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"` + Author + `"}'::jsonb end,
	       '{"seeded":true}', false, $2::timestamptz + s * interval '1 second', $2::timestamptz + s * interval '1 second'
	from (select coalesce(max(seq), 0) as top from events where issue_key = '` + BigIssue + `') earlier,
	     generate_series(1, $3::int) s`

const sessionEventsStatement = `
	insert into events (project_key, seq, type, actor, payload, notify, published_at, created_at)
	select '` + SecondProject + `', j + 1, (` + eventTypes + `)[j % 3 + 1],
	       jsonb_build_object('kind', 'session', 'id', ($1::text[])[(j * 3) % cardinality($1::text[]) + 1]),
	       '{"seeded":true}', false,
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second',
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second'
	from generate_series(0, $3::int - 1) j`

const settleCountersStatement = `
	with issue_top as (
		update issues i set last_seq = e.seq, last_event_at = e.created_at, last_event_at_seq = e.seq
		from (select distinct on (issue_key) issue_key, seq, created_at from events
		      where issue_key in (select key from issues where project_key in ` + seedProjects + `)
		      order by issue_key, seq desc) e
		where e.issue_key = i.key
		returning 1
	), artifact_top as (
		update artifacts a set last_seq = e.top
		from (select artifact_id, max(seq) as top from events
		      where artifact_id in (select id from artifacts where project_key in ` + seedProjects + `)
		      group by artifact_id) e
		where e.artifact_id = a.id
		returning 1
	)
	update projects p set last_seq = e.top
	from (select project_key, max(seq) as top from events where project_key in ` + seedProjects + ` group by project_key) e
	where e.project_key = p.key`

const seedProjects = `('` + ListsProject + `', '` + SecondProject + `')`

const (
	rootsStatement = `
	insert into messages (id, author, body, target, created_at)
	select md5($1::text || 'root/' || i)::uuid, jsonb_build_object('kind', 'user', 'id', $2::text), 'Question ' || i,
	       'session:' || ($3::text[])[i % cardinality($3::text[]) + 1], $5::timestamptz + i * interval '2 minutes'
	from generate_series(0, $4::int - 1) i`
	answersStatement = `
	insert into messages (id, author, body, target, in_reply_to, created_at)
	select md5($1::text || 'answer/' || i)::uuid, jsonb_build_object('kind', 'session', 'id', ($2::text[])[i % cardinality($2::text[]) + 1]),
	       'Answer ' || i, 'session:' || ($2::text[])[i % cardinality($2::text[]) + 1], md5($1::text || 'root/' || i)::uuid,
	       $4::timestamptz + i * interval '2 minutes' + interval '1 minute'
	from generate_series(0, $3::int - 1) i`
	answersAgainStatement = `
	insert into messages (id, author, body, target, in_reply_to, created_at)
	select md5($1::text || 'answer-again/' || i)::uuid, jsonb_build_object('kind', 'session', 'id', ($2::text[])[i % cardinality($2::text[]) + 1]),
	       'More on ' || i, 'session:' || ($2::text[])[i % cardinality($2::text[]) + 1], md5($1::text || 'answer/' || i)::uuid,
	       $4::timestamptz + i * interval '2 minutes' + interval '2 minutes'
	from generate_series(0, $3::int - 1) i where i % 2 = 0`
	ownRepliesStatement = `
	insert into messages (id, author, body, target, in_reply_to, created_at)
	select md5($1::text || 'own-reply/' || i)::uuid, jsonb_build_object('kind', 'user', 'id', $2::text), 'And ' || i,
	       'session:' || ($3::text[])[i % cardinality($3::text[]) + 1], md5($1::text || 'root/' || i)::uuid,
	       $5::timestamptz + i * interval '2 minutes' + interval '90 seconds'
	from generate_series(0, $4::int - 1) i where i % 3 = 0`
	readMarksStatement = `
	insert into user_agent_read (login, session_id, read_through)
	select $1::text, ($2::text[])[k + 1],
	       $4::timestamptz + (k + ((($3::int - k + n - 1) / n) / 2) * n) * interval '2 minutes' + interval '30 seconds'
	from (select cardinality($2::text[]) as n) sessions, generate_series(0, least(n, $3::int) - 1) k
	where k % 3 = 0`
	clearsStatement = `
	insert into user_agent_state (login, session_id, cleared_before)
	select $1::text, ($2::text[])[k + 1],
	       $4::timestamptz + (k + ((($3::int - k + n - 1) / n) / 3) * n) * interval '2 minutes' + interval '30 seconds'
	from (select cardinality($2::text[]) as n) sessions, generate_series(0, least(n, $3::int) - 1) k
	where k % 5 = 0`
	pinsStatement = `
	insert into user_agent_pin (login, session_id, pinned_at)
	select $1::text, ($2::text[])[k + 1], $3::timestamptz + k * interval '1 minute'
	from generate_series(0, cardinality($2::text[]) - 1) k
	where k % 4 = 0`
	repliesReadStatement = `
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $2::text, ($3::text[])[i % cardinality($3::text[]) + 1], md5($1::text || 'answer/' || i)::uuid
	from generate_series(0, $4::int - 1) i
	where i % 7 = 3 and i + cardinality($3::text[]) < $4::int`
	messageMarksStatement = `
	insert into user_agent_thread_dismissed (login, message_id, dismissed_at)
	select $2::text, md5($1::text || 'root/' || i)::uuid, $4::timestamptz + i * interval '2 minutes' + interval '10 minutes'
	from generate_series(0, $3::int - 1) i`
	issueMarksStatement = `
	insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
	select $1::text, '` + SecondProject + `-' || (n + 2), n % 10 = 0, n % 5,
	       case when n % 7 = 0 then '["b-1"]' else '[]' end::jsonb, n
	from generate_series(1, $2::int) n`
	documentMarksStatement = `
	insert into user_document_reads (login, artifact_id, version, read_at)
	select $1::text, md5('` + idPrefix + `mark-document/' || n)::uuid, 1, $3::timestamptz + n * interval '1 minute'
	from generate_series(1, $2::int) n`
	threadMarksStatement = `
	insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, dismissed_at)
	select $1::text, md5('` + idPrefix + `issue-comment/' || n)::uuid, 'comment', '` + ListsProject + `', '` + BigIssue + `',
	       $4::timestamptz + n * interval '1 second' + interval '1 minute',
	       case when n % 9 = 0 then $4::timestamptz + n * interval '1 second' + interval '1 hour' end
	from (select n from generate_series(1, $2::int) n where n % 10 <> 5 and n % 25 <> 0 order by n limit $3::int) roots`
	askMarksStatement = `
	insert into user_ask_snooze (login, ask_id, snoozed_until)
	select $1::text, md5('` + idPrefix + `ask/' || k)::uuid, $3::timestamptz + interval '40 days' + k * interval '1 minute'
	from generate_series(0, $2::int - 1) k`
)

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
