// Package textversionstest holds what the tests of more than one package write and read around
// the keyword table, search_text_versions, which the fill of package textversions writes from
// the event log: a test's transactions (Commit, and for one held open BeginTransaction), the
// project and the issues the tests' events name (SeedProject, SeedIssue, InsertIssue), an issue's
// events (WrittenIssue.Event, WrittenIssue.InsertVersion) and their append through the broker
// (AppendEvents, and in a transaction of their own CommitEvents), an issue's run of events of
// every type a keyword rule reads (WriteIssue), a fixture of production's shape
// (WriteProductionShape), a fixture of short specs that holds each kind of spec version the
// keyword table's pass must handle (WriteVersionKinds, WriteHalvedVersion), and a spec version's
// document vector that differs from its markdown's (WriteDifferingSpecVector), with what those
// writers fail through (Failer) and the run of them a filled template's Fill makes
// (WriteFixture), the rows the fill wrote for given events (RowsOf, RequireRowsOf,
// RequireOnlyRowsOf, AwaitRowsUntil, AwaitRows), each row's stored vector and the rows the pass
// marks (RowVectors, MarkedKeys), the fill's cursor (Cursor), the fill run as a serving process
// runs it (StartFill), and the switch that holds the fill's spec-vector pass (HoldSpecVectors). A
// later rules version or a change of the schema changes them here, once, for the tests of
// textversions, of the API and of the dispatch command.
//
// It is an ordinary package rather than a _test.go file because Go cannot share test-only code
// across packages; only tests import it. It does not import textversions, whose own tests import
// it.
package textversionstest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/testdbcost"
)

// Project is the project SeedProject writes, which the issues of InsertIssue, and so of
// WriteIssue and of SeedIssue, are in.
const Project = "ACME"

// Issue is the issue SeedIssue writes, ACME-1, on which the tests that write comment events alone
// write them. WriteIssue writes the issue of its number itself, so a test writes ACME-1 through
// one of the two.
const Issue = Project + "-1"

// author is the user the events of these helpers name as their actor.
var author = model.Actor{Kind: "user", ID: "alice"}

// Failer is what the helpers that write a fixture fail through and take their context from: a
// test's t, which *testing.T and *testing.B satisfy, or the failer WriteFixture runs a filled
// template's writes through (storetest.Filled), since a Fill is given a context and a store and
// no test. testing.TB cannot be implemented outside package testing, and those helpers call
// nothing of it but these three methods, so they take a Failer.
type Failer interface {
	Helper()
	Fatalf(format string, args ...any)
	Context() context.Context
}

// WriteFixture runs write, a filled template's writes of its fixture (storetest.Filled), through
// a Failer whose Context is ctx, the Fill's, and answers the error the write failed with, nil
// where write returned. A template's Fill runs outside any test, before the tests or inside the
// one run that every test cloning the template waits on, so no test's t can fail the write, and
// the Fill must answer its failure as an error for storetest to fail each of those tests with.
// The Failer's Fatalf therefore panics, and WriteFixture recovers that panic and answers it, so
// the write stops at its first failure as a test's Fatalf stops it. Any other panic goes on.
func WriteFixture(ctx context.Context, write func(Failer)) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(fixtureFailure)
		if !ok {
			panic(recovered)
		}
		err = failure.err
	}()
	write(fixtureFailer{ctx: ctx})
	return nil
}

// fixtureFailer is the Failer WriteFixture runs its write through: its Context is the Fill's, and
// its Fatalf panics with a fixtureFailure, which WriteFixture recovers.
type fixtureFailer struct{ ctx context.Context }

func (fixtureFailer) Helper() {}

func (f fixtureFailer) Context() context.Context { return f.ctx }

func (fixtureFailer) Fatalf(format string, args ...any) {
	panic(fixtureFailure{err: fmt.Errorf(format, args...)})
}

// fixtureFailure is the panic of fixtureFailer's Fatalf.
type fixtureFailure struct{ err error }

// startSeed starts a seed span of key (testdbcost.Start) for the test t is, or for no test's where
// t is the failer a filled template's Fill writes through (WriteFixture), since no test owns that
// work. Where nothing records it returns nil without reading t, as Start does.
func startSeed(t Failer, key string) *testdbcost.Span {
	if !testdbcost.Recording() {
		return nil
	}
	test, _ := t.(testing.TB)
	return testdbcost.Start(test, "seed", key)
}

// SeedProject writes project ACME, timed as a seed span of t's (startSeed).
func SeedProject(t Failer, database *store.Store) {
	t.Helper()
	seed := startSeed(t, "textversionstest.SeedProject")
	if seed != nil {
		seed.Set(testdbcost.DB(database.Pool.Config().ConnConfig.Database))
	}
	_, err := database.Pool.Exec(t.Context(),
		`insert into projects (key, name, default_assignee) values ($1, 'Acme', 'alice')`, Project)
	seed.End(err)
	if err != nil {
		t.Fatalf("seed the project: %v", err)
	}
}

// SeedIssue writes project ACME (SeedProject) and its issue ACME-1, Issue, with no primary
// document (InsertIssue), timed as one seed span of t's (testdbcost).
func SeedIssue(t testing.TB, database *store.Store) {
	t.Helper()
	seed := testdbcost.Start(t, "seed", "textversionstest.SeedIssue")
	if seed != nil {
		seed.Set(testdbcost.DB(database.Pool.Config().ConnConfig.Database))
	}
	SeedProject(t, database)
	Commit(t, database, func(tx pgx.Tx) { InsertIssue(t, tx, 1, "Rotate the signing keys") })
	seed.End(nil)
}

// Commit runs write in a transaction of its own on database and commits it, failing the test on
// any error. The transaction ends before Commit returns, on every way out: one that write fails
// the test in, or that does not commit, is rolled back on context.Background(), so a test whose
// context is done still ends it. A test that holds a transaction open while others run begins it
// with BeginTransaction.
func Commit(t Failer, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	write(tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the transaction: %v", err)
	}
}

// BeginTransaction begins a transaction on database for a test that holds it open while other
// transactions run, and answers it and its start (TransactionStart). The test ends it on every
// way out by deferring, at once,
//
//	defer func() { _ = tx.Rollback(context.Background()) }()
//
// which does nothing once the test committed or rolled the transaction back itself. A test that
// begins a transaction, writes and commits uses Commit.
func BeginTransaction(t testing.TB, database *store.Store) (pgx.Tx, time.Time) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	// TransactionStart fails the test where it cannot read the start, before the caller has
	// deferred the transaction's end, so this ends it then.
	held := false
	defer func() {
		if !held {
			_ = tx.Rollback(context.Background())
		}
	}()
	startedAt := TransactionStart(t, tx)
	held = true
	return tx, startedAt
}

// TransactionStart is the start of tx, which is the xact_start pg_stat_activity shows for it and
// the created_at of every event it writes.
func TransactionStart(t testing.TB, tx pgx.Tx) time.Time {
	t.Helper()
	var startedAt time.Time
	if err := tx.QueryRow(t.Context(), `select now()`).Scan(&startedAt); err != nil {
		t.Fatalf("read the transaction's start: %v", err)
	}
	return startedAt
}

// Written is an event a test wrote and how many keyword versions it starts.
type Written struct {
	ID       int64
	Versions int
}

// OneEach is the events ids, each starting one version, as the comment.created of a new comment
// does.
func OneEach(ids ...int64) []Written {
	written := make([]Written, len(ids))
	for index, id := range ids {
		written[index] = Written{ID: id, Versions: 1}
	}
	return written
}

// WriteIssue writes issue ACME-n of Project, which must be there (SeedProject), with its primary
// document at versions 1 and 2, and seventeen events of it in id order, in one transaction, the
// events appended through broker as the routes append them: one of every type a rule reads, each
// changing the text it reads, so each starts one version, and two that start none, an
// issue.updated that keeps the title and an issue.claimed, a type no rule reads. It answers each
// event with the versions it starts. It fails through t, a Failer, so a filled template's Fill
// writes it as a test does. The writing is timed as a seed span of t's (startSeed).
func WriteIssue(t Failer, database *store.Store, broker *events.Broker, n int) []Written {
	t.Helper()
	seed := startSeed(t, "textversionstest.WriteIssue")
	if seed != nil {
		seed.Set(testdbcost.DB(database.Pool.Config().ConnConfig.Database))
	}
	var written []Written
	Commit(t, database, func(tx pgx.Tx) { written = writeIssue(t, tx, broker, n) })
	seed.End(nil)
	return written
}

// writeIssue writes WriteIssue's issue ACME-n, its primary document and its events in tx, and
// answers each event with the versions it starts.
func writeIssue(t Failer, tx pgx.Tx, broker *events.Broker, n int) []Written {
	t.Helper()
	title := fmt.Sprintf("Rotate the signing keys of region %d", n)
	issue := InsertIssue(t, tx, n, title, fmt.Sprintf("# Rotation %d\n\nMove each signing key to its successor.", n))
	second := issue.InsertVersion(t, tx, 2,
		fmt.Sprintf("# Rotation %d\n\nMove each signing key of region %d to its successor, then audit the verifiers.", n, n))

	key := issue.Key
	comment, message, ask := uuid.NewString(), uuid.NewString(), uuid.NewString()
	post := issue.postEvent
	askEvent := func(eventType, question string, answer *model.AskAnswer) model.Event {
		return issue.askEvent(eventType, ask, question, answer)
	}
	note := "Rotate them before the audit."
	steps := []struct {
		event    model.Event
		versions int
	}{
		{issue.Event("issue.created", title), 1},
		{second, 1},
		{issue.Event("issue.updated", title+", then audit"), 1},
		{issue.Event("issue.updated", title+", then audit"), 0},
		{model.Event{IssueKey: &key, Type: "issue.claimed", Actor: author, Payload: map[string]any{"key": key}}, 0},
		{issue.Event("issue.closed", title+", audited"), 1},
		{post("comment.created", comment, "The verifiers read the old key until Monday."), 1},
		{post("comment.answered", uuid.NewString(), "Monday works; the audit starts Tuesday."), 1},
		{post("comment.edited", comment, "The verifiers read the old key until Tuesday."), 1},
		{post("message.created", message, "Can the rotation wait for the freeze to end?"), 1},
		{post("message.answered", uuid.NewString(), "It can; the freeze ends Friday."), 1},
		{post("message.edited", message, "Can the rotation wait until the freeze ends on Friday?"), 1},
		{post("comment.deleted", comment, ""), 1},
		{post("message.deleted", message, ""), 1},
		{askEvent("ask.opened", "Rotate the keys now?", nil), 1},
		{askEvent("ask.edited", "Rotate the signing keys now?", nil), 1},
		{askEvent("ask.answered", "Rotate the signing keys now?",
			&model.AskAnswer{User: "alice", Selected: []string{"Rotate now"}, Text: &note, At: time.Now()}), 1},
	}
	appended := make([]model.Event, len(steps))
	for index, step := range steps {
		appended[index] = step.event
	}
	ids := AppendEvents(t, tx, broker, appended...)
	out := make([]Written, len(ids))
	for index, id := range ids {
		out[index] = Written{ID: id, Versions: steps[index].versions}
	}
	return out
}

// WrittenIssue is an issue InsertIssue wrote: its number, its key, the title it was written with
// and its primary document's id, "" for an issue written with none.
type WrittenIssue struct {
	N                    int
	Key, Title, Artifact string
}

// InsertIssue writes issue ACME-n of Project, which must be there (SeedProject), with title, in
// tx, and with markdown its primary document too, at versions 1 onwards, one for each of markdown
// in order. They are all made in tx, so version 1 is made at the created_at of an issue.created
// tx appends, as the create route writes them. It answers the issue.
func InsertIssue(t Failer, tx pgx.Tx, n int, title string, markdown ...string) WrittenIssue {
	t.Helper()
	ctx := t.Context()
	issue := WrittenIssue{N: n, Key: fmt.Sprintf("%s-%d", Project, n), Title: title}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', 'A')
	`, issue.Key, Project, n, title); err != nil {
		t.Fatalf("insert issue %s: %v", issue.Key, err)
	}
	if len(markdown) == 0 {
		return issue
	}
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue.Key, Project).Scan(&issue.Artifact); err != nil {
		t.Fatalf("insert the primary document of %s: %v", issue.Key, err)
	}
	for index, text := range markdown {
		issue.insertVersion(t, tx, index+1, text)
	}
	return issue
}

// Event is an issue.* event of type eventType of the issue with title, as the routes write one:
// its payload names the issue's key, the title and the issue's primary document.
func (issue WrittenIssue) Event(eventType, title string) model.Event {
	key := issue.Key
	return model.Event{IssueKey: &key, Type: eventType, Actor: author,
		Payload: map[string]any{"key": issue.Key, "title": title, "primary_artifact_id": issue.Artifact}}
}

// postEvent is a comment.* or message.* event of type eventType of the post id on the issue, with
// body, as the routes write one for a body its event carries whole.
func (issue WrittenIssue) postEvent(eventType, id, body string) model.Event {
	key := issue.Key
	return model.Event{IssueKey: &key, Type: eventType, Actor: author,
		Payload: map[string]any{"id": id, "issue_key": key, "body": body}}
}

// askEvent is an ask.* event of type eventType of the ask id on the issue, a question with two
// options, as the routes write one: open, with answer where it is answered.
func (issue WrittenIssue) askEvent(eventType, id, question string, answer *model.AskAnswer) model.Event {
	key := issue.Key
	return model.Event{IssueKey: &key, Type: eventType, Actor: author, Payload: model.AskEventPayload{Ask: model.Ask{
		ID: id, IssueKey: &key, Author: author, Kind: "question", Question: question, State: "open",
		Options: []model.AskOption{{Label: "Rotate now"}, {Label: "Wait a week"}}, Answer: answer,
	}}}
}

// InsertVersion writes version number of the issue's primary document, of markdown, in tx, and
// answers the artifact.version event that the route that writes a version appends with it.
func (issue WrittenIssue) InsertVersion(t Failer, tx pgx.Tx, number int, markdown string) model.Event {
	t.Helper()
	issue.insertVersion(t, tx, number, markdown)
	return issue.versionEvent(number, len(markdown))
}

// versionEvent is the artifact.version event of version number of the issue's primary document,
// of size bytes, as the route that writes a version appends it.
func (issue WrittenIssue) versionEvent(number, size int) model.Event {
	key := issue.Key
	return model.Event{IssueKey: &key, Type: "artifact.version", Actor: author,
		Payload: map[string]any{"artifact_id": issue.Artifact, "version": map[string]any{"number": number, "size": size}}}
}

// insertVersion writes version number of the issue's primary document, of markdown, in tx.
func (issue WrittenIssue) insertVersion(t Failer, tx pgx.Tx, number int, markdown string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, $2, $3, '[]')`,
		issue.Artifact, number, markdown); err != nil {
		t.Fatalf("insert version %d of %s's primary document: %v", number, issue.Key, err)
	}
}

// insertNoMarkdownVersion writes version number of the issue's primary document in tx as a file
// uploaded with no markdown, whose document vector is null, and answers the artifact.version event
// that the route that writes a version appends with it.
func (issue WrittenIssue) insertNoMarkdownVersion(t Failer, tx pgx.Tx, number int) model.Event {
	t.Helper()
	const content = "%PDF-1.7 a spec version uploaded as a file, with no markdown"
	if _, err := tx.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, authors)
		values ($1::uuid, $2, $3, 'application/pdf', $4, '[]')`, issue.Artifact, number, []byte(content), len(content)); err != nil {
		t.Fatalf("insert version %d of %s's primary document, with no markdown: %v", number, issue.Key, err)
	}
	return issue.versionEvent(number, len(content))
}

// AppendEvents appends events through broker in tx, in order, queued in one write as the routes
// queue theirs (store.RunWrite), and answers their ids in the same order.
func AppendEvents(t Failer, tx pgx.Tx, broker *events.Broker, appended ...model.Event) []int64 {
	t.Helper()
	ids := make([]int64, 0, len(appended))
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		for _, e := range appended {
			if err := broker.QueueAppend(batch, e, func(written model.Event) { ids = append(ids, written.ID) }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append %d events: %v", len(appended), err)
	}
	return ids
}

// CommitEvents appends events through broker in a transaction of their own (Commit), in order
// (AppendEvents), and answers their ids in the same order.
func CommitEvents(t Failer, database *store.Store, broker *events.Broker, appended ...model.Event) []int64 {
	t.Helper()
	var ids []int64
	Commit(t, database, func(tx pgx.Tx) { ids = AppendEvents(t, tx, broker, appended...) })
	return ids
}
