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
// version form's migrations. The roster row is written with the very statement the server stores
// a listener answer with (storeRouteRosterQuery).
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

// DB is what Seed writes through: a store's pool (store.Pool) and a plain pgx pool are both one.
type DB interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row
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

// rosterTTL is how long the stored roster serves reads: ten years, so every read the corpus
// serves takes the stored row and asks no listener.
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
	// Sessions is the roster's size.
	Sessions int
	// SessionEvents are events written by sessions: the j'th by the session at index 3j mod
	// Sessions, so every third session has these events and the others none of them.
	SessionEvents int
	// Asks are the asks of the four owners, every state, written mostly by sessions, each with
	// the ask.opened event the server appends with it (askOpenedEventsStatement), which its
	// author's activity counts.
	Asks int
	// IssueComments and IssueEvents are BigIssue's, whose events follow the ask.opened of its ask
	// (Corpus.IssueAsk); DocumentComments the big document's.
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
	Sizes Sizes
	// Sessions is the stored roster, in the order it was stored (by index, SessionID).
	Sessions     []envoy.Session
	RosterSentAt time.Time
	// AnchorDocument is BigIssue's document its anchored comments name; BigDocument is
	// ListsProject's document with Sizes.DocumentComments comments.
	AnchorDocument string
	BigDocument    string
	// OpenIssues, ClosedIssues and AskDocuments own the asks, in the order the asks cycle them.
	OpenIssues   []string
	ClosedIssues []string
	AskDocuments []string
	// Asks are the asks by their number; IssueAsk is BigIssue's ask and DocumentAsk the big
	// document's, whose threads some of their comments are in.
	Asks        []string
	IssueAsk    string
	DocumentAsk string
	// IssueComments and DocumentComments are the comments by their number less one.
	IssueComments    []string
	DocumentComments []string
	// MarkIssues and MarkDocuments are the issues and documents the issue and document marks name.
	MarkIssues    []string
	MarkDocuments []string
	People        []PersonCorpus
}

// PersonCorpus is what Seed wrote for one person.
type PersonCorpus struct {
	Login string
	// Sessions are the sessions its threads go to, the agent marks' sessions among them.
	Sessions []string
	// Roots are its direct messages, by thread; Replies every reply under them: each session's
	// answer, the session's reply to that answer and the person's own reply.
	Roots   []string
	Replies []string
	// The targets of its stored marks, by kind.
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

// idPrefix begins every name ID hashes, in Go and in the statements' md5(...)::uuid alike.
const idPrefix = "listseed/"

// ID is the id the seed gives row n of kind: md5("listseed/<kind>/<n>") read as a uuid, which is
// what the statements below write as md5('listseed/' || kind || '/' || n)::uuid.
func ID(kind string, n int) string {
	sum := md5.Sum([]byte(idPrefix + kind + "/" + strconv.Itoa(n)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// rootComment is whether comment n of a list is a root: neither a reply (n%10 == 5) nor in an
// ask's thread (n%25 == 0). The comment statements below decide both by the same tests.
func rootComment(n int) bool { return n%10 != 5 && n%25 != 0 }

// check refuses sizes the corpus cannot be written to.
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

// Seed writes the corpus sizes describes on a migrated, empty Dispatch database and answers what
// it wrote. It writes each part in a statement of its own, so a failure names the part.
func Seed(ctx context.Context, db DB, sizes Sizes) (Corpus, error) {
	if err := sizes.check(); err != nil {
		return Corpus{}, err
	}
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

	// The thread asks are the asker of ask 0's (asksStatement), the roster's second session, so
	// their ask.opened events add no event to the first session's.
	threadAsker := sessionIDs[1%len(sessionIDs)]
	// Every ask this seed writes, whose ask.opened events it writes after them. The statements
	// that read asks and events back name these ids, and this seed's owners, so a database that
	// already holds rows of its own (the load test's stack, seeded before this) keeps them as
	// they were.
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
		{"the issue's comments", issueCommentsStatement, []any{sessionIDs, corpus.AnchorDocument, corpus.IssueAsk, Epoch, sizes.IssueComments}},
		{"the document's comments", documentCommentsStatement, []any{sessionIDs, corpus.BigDocument, corpus.DocumentAsk, Epoch, sizes.DocumentComments}},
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
	if err := db.QueryRow(ctx, storeRosterStatement,
		true, roster, now, rosterTTL.Seconds(), rosterTTL.Seconds(), "", "").Scan(&stored); err != nil {
		return Corpus{}, fmt.Errorf("listseed: store the roster: %w", err)
	}
	return corpus, nil
}

// rosterSession is the roster's i'th session of n. Its last_seen spreads the sessions over the
// minutes before newest in an order that is not their ids' ((i*7919) mod n), two sessions to each
// value, so the list's order by last_seen and then by id is tested on ties as well. Every tenth
// session is unresponsive, every fourth sits in a tmux pane, a third name no host (the list
// answers their machine_id for it), and the first forty hold a role.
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

// markIssueKey is the key of the n'th issue the issue marks name: SecondProject's issues from 3,
// past the two that own asks.
func markIssueKey(n int) string { return SecondProject + "-" + strconv.Itoa(n+2) }

// seedPerson writes person's threads and marks, and answers their ids. Thread i goes to session
// i mod ThreadSessions, root at Epoch + 2i minutes; the session answers it a minute later, and
// answers its own answer at two minutes on every second thread; the person replies to the root
// at 90 seconds on every third. Of the threads' sessions, by their position k, every third holds
// a read mark and every fifth a Clear, each just after the root of a thread half (a third, for the
// Clear) of the way through the session's threads, so a session with one thread keeps that
// thread's answers unread; every fourth is pinned. An answer is read by its id on every seventh
// thread that a later thread of the same session follows, so every session's newest answers stay
// unread whatever the person's number of threads.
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

// projectsStatement writes the two projects; $1 is how many issues the marks name, which
// SecondProject numbers from 3.
const projectsStatement = `
	insert into projects (key, name, default_assignee, next_number)
	values ('` + ListsProject + `', 'Lists', '` + Author + `', 4),
	       ('` + SecondProject + `', 'Lists two', '` + Author + `', $1::int + 3)`

// issuesStatement writes BigIssue and the open and closed issues that own asks, and the $2 issues
// the marks name, open, from SecondProject-3; $1 is Epoch.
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

// The names of the three documents that own comments or asks (documentsStatement), each of whose
// first version's text is its name as a heading (documentVersionSteps).
const (
	anchorsDocument = "anchors.md"
	bigDocument     = "big-document.md"
	asksDocument    = "asks.md"
)

// documentsStatement writes BigIssue's anchor document ($1), ListsProject's document with many
// comments ($2), SecondProject's document that owns asks ($3) and the $5 documents the marks name;
// $4 is Epoch.
const documentsStatement = `
	insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
	values ($1::uuid, '` + BigIssue + `', '` + ListsProject + `', 'anchors', '` + anchorsDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz),
	       ($2::uuid, null, '` + ListsProject + `', 'big-document', '` + bigDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz),
	       ($3::uuid, null, '` + SecondProject + `', 'asks', '` + asksDocument + `', 'doc', '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz)
	union all
	select md5('` + idPrefix + `mark-document/' || n)::uuid, null, '` + SecondProject + `', 'mark-' || n, 'mark-' || n || '.md', 'doc',
	       '{"kind":"user","id":"` + Author + `"}'::jsonb, $4::timestamptz + n * interval '1 second'
	from generate_series(1, $5::int) n`

// documentName is a document of documentsStatement by its id and its name.
type documentName struct{ id, name string }

// seedStep is one statement Seed runs, with its arguments, named by what it writes.
type seedStep struct {
	what      string
	statement string
	arguments []any
}

// documentVersionSteps are the steps that write the first version of each of documents, by the
// author at Epoch, whose text is the document's name as a heading: each the version accessor's
// insert (versions.Insert), with the version's form row and the schema version of that text read
// back as a stored version is read (pmdoc.ParseRendering).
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

// asksStatement writes the $2 asks: ask k is owned, by k mod 5, by the open issues, the closed
// issues and the documents ($4) of both projects, and stands, by (k / 5) mod 4, open, answered,
// resolved or withdrawn (resolved with the kind an issue's close writes). Every tenth is the
// asking person's; the rest are by session ((k / 2) * 11 + 1) mod the roster's size of $1, so a
// session asks two in a row. $3 is Epoch. Each ask's ask.opened is askOpenedEventsStatement's.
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

// threadAsksStatement writes BigIssue's open ask ($1) and the big document's ($5) open ask ($2),
// both by session $3, whose threads hold every 25th comment of their lists; $4 is Epoch.
const threadAsksStatement = `
	insert into asks (id, issue_key, artifact_id, author, question, created_at)
	values ($1::uuid, '` + BigIssue + `', null, jsonb_build_object('kind', 'session', 'id', $3::text), 'Which way for the issue?', $4::timestamptz),
	       ($2::uuid, null, $5::uuid, jsonb_build_object('kind', 'session', 'id', $3::text),
	        'Which way for the document?', $4::timestamptz)`

// askOpenedEventsStatement appends the ask.opened event of each of this seed's asks ($1), as the
// server's ask writer appends it in the ask's own transaction (api/asks.go's openAsk, through
// events.Broker's QueueAppendWithLogins): owned by the ask's owner, by the ask's author, at the
// ask's created_at (the transaction's now(), which the row and the event share), its payload the
// ask as it opened (model.NewAskEventPayload over the open ask, no reference moved: the questions
// name nothing) with the thread_logins its insert reads from user_threads, which the ask's insert
// trigger left. Every read of an ask resolves this event (events.OpenedEventIDs) and fails the
// request when there is none, and a read at a cut finds an ask only by its events (asof's asks
// shadow). It runs before any other event of this seed's owners is written, so each owner's events
// are numbered from its first ask's, in the order of the asks' times, and their ids follow that
// order, as the broker draws both under the owner's lock; each is published, as every event the
// seed writes is. A settled ask's later events (ask.answered, ask.resolved) are not written: at a
// cut after its settling, an ask reads open, from this event. The asks of other owners, which a
// database seeded before this one holds with their events, are not read.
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

// askOpenedIdentityStatement records the own id of each ask.opened event of this seed's asks ($1)
// in its payload (opened_event_id), as the broker's statement after the event's insert does
// ("record ask.opened event identity").
const askOpenedIdentityStatement = `
	update events set payload = jsonb_set(payload, '{opened_event_id}', to_jsonb(id))
	where type = 'ask.opened' and payload->>'id' = any($1::text[]) and not payload ? 'opened_event_id'`

// The comment lists' shape, comment n of each: a session's on every third and Author's
// otherwise; in the thread of the list's ask on every 25th; a reply to comment n-1 on every
// n%10 == 5; deleted an hour later on every n%20 == 7; and written at Epoch + n seconds, but for
// every n%50 == 2, which takes comment n-1's time, so the list's order by created_at and then by
// id is tested on ties. An issue's comment that is no ask's is anchored in the issue's document
// on three in four.
const (
	issueCommentsStatement = `
	insert into comments (id, issue_key, author, body, anchor, reply_to, ask_id, created_at, deleted_at, deleted_by)
	select md5('` + idPrefix + `issue-comment/' || n)::uuid, '` + BigIssue + `',` + commentAuthor + `,
	       'Comment ' || n || ' on the issue.',
	       case when n % 25 <> 0 and n % 4 <> 0 then jsonb_build_object('artifact_id', $2::text, 'quote', 'line ' || n) end,
	       case when n % 10 = 5 then md5('` + idPrefix + `issue-comment/' || (n - 1))::uuid end,
	       case when n % 25 = 0 then $3::uuid end,` + commentTimes + `
	from generate_series(1, $5::int) n`
	documentCommentsStatement = `
	insert into comments (id, artifact_id, author, body, reply_to, ask_id, created_at, deleted_at, deleted_by)
	select md5('` + idPrefix + `document-comment/' || n)::uuid, $2::uuid,` + commentAuthor + `,
	       'Comment ' || n || ' on the document.',
	       case when n % 10 = 5 then md5('` + idPrefix + `document-comment/' || (n - 1))::uuid end,
	       case when n % 25 = 0 then $3::uuid end,` + commentTimes + `
	from generate_series(1, $5::int) n`
	commentAuthor = `
	       case when n % 3 = 0 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[n % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"` + Author + `"}'::jsonb end`
	commentTimes = `
	       $4::timestamptz + (n - case when n % 50 = 2 then 1 else 0 end) * interval '1 second',
	       case when n % 20 = 7 then $4::timestamptz + n * interval '1 second' + interval '1 hour' end,
	       case when n % 20 = 7 then '{"kind":"user","id":"` + Author + `"}'::jsonb end`
)

// eventTypes are the filler events' types, as cmd/dispatch-seed writes its filler events (its
// eventTurns): types the keyword fill passes over, the first three a session's and the last two
// a person's, each with a payload that only says it is seeded.
const eventTypes = `array['child.added', 'child.status', 'comment.resolved', 'message.accepted', 'artifact.version.created']`

// issueEventsStatement writes BigIssue's $3 events, a second apart from Epoch ($2), numbered on
// from the issue's events before them (the ask.opened of its ask, at Epoch), three in five by a
// session of $1 and the rest by Author, each published.
const issueEventsStatement = `
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select '` + BigIssue + `', earlier.top + s, (` + eventTypes + `)[(s - 1) % 5 + 1],
	       case when (s - 1) % 5 < 3 then jsonb_build_object('kind', 'session', 'id', ($1::text[])[s % cardinality($1::text[]) + 1])
	            else '{"kind":"user","id":"` + Author + `"}'::jsonb end,
	       '{"seeded":true}', false, $2::timestamptz + s * interval '1 second', $2::timestamptz + s * interval '1 second'
	from (select coalesce(max(seq), 0) as top from events where issue_key = '` + BigIssue + `') earlier,
	     generate_series(1, $3::int) s`

// sessionEventsStatement writes the $3 sessions' events on SecondProject: event j by session 3j
// mod the roster's size of $1, at a time drawn across 30 days from Epoch ($2) by j.
const sessionEventsStatement = `
	insert into events (project_key, seq, type, actor, payload, notify, published_at, created_at)
	select '` + SecondProject + `', j + 1, (` + eventTypes + `)[j % 3 + 1],
	       jsonb_build_object('kind', 'session', 'id', ($1::text[])[(j * 3) % cardinality($1::text[]) + 1]),
	       '{"seeded":true}', false,
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second',
	       $2::timestamptz + ((j::bigint * 7919) % 2592000) * interval '1 second'
	from generate_series(0, $3::int - 1) j`

// settleCountersStatement brings each owner's last_seq to the highest seq it carries, and each
// issue's newest-event pair with it, as cmd/dispatch-seed's settleEventCounters does, so a write
// after the seed takes the next seq rather than failing the unique (owner, seq): the issues and the
// documents that own asks carry their ask.opened events, and SecondProject the sessions' events.
// It settles this seed's owners alone, the two projects and their issues and documents, so the
// counters of a database seeded before this one stay as its own writers left them.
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

// seedProjects is the seed's two projects as a list of SQL literals.
const seedProjects = `('` + ListsProject + `', '` + SecondProject + `')`

// The statements of one person's threads and marks. Each takes the person's id prefix as $1
// where it names a message by id, the login, and the thread sessions as a text[]; thread i goes
// to session i mod the array's length.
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
	// A session at position k of n sessions holds the threads k, k+n, ... below the person's
	// thread count $3: (($3 - k + n - 1) / n) of them.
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
	// The first $3 roots dismissed ten minutes after each was sent, after every answer under it,
	// as a dismissal is; written after the answers, whose insert would clear it.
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
	// The first $3 root comments of BigIssue's $2, marked as a person's comment threads are: read
	// a minute after the root, and every ninth dismissed an hour later.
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

// storeRosterStatement is the statement the server stores a listener answer with
// (storeRouteRosterQuery, internal/dispatch/api/issue_route_status.go), word for word, so the
// roster row is written as every build writes it and a trigger on it fires as it fires there.
const storeRosterStatement = `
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
	returning true`
