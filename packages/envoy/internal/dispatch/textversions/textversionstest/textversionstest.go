package textversionstest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const Project = "ACME"

const Issue = Project + "-1"

var author = model.Actor{Kind: "user", ID: "alice"}

type Failer interface {
	Helper()
	Fatalf(format string, args ...any)
	Context() context.Context
}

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

type fixtureFailer struct{ ctx context.Context }

func (fixtureFailer) Helper() {}

func (f fixtureFailer) Context() context.Context { return f.ctx }

func (fixtureFailer) Fatalf(format string, args ...any) {
	panic(fixtureFailure{err: fmt.Errorf(format, args...)})
}

type fixtureFailure struct{ err error }

func SeedProject(t Failer, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(),
		`insert into projects (key, name, default_assignee) values ($1, 'Acme', 'alice')`, Project); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
}

func SeedIssue(t testing.TB, database *store.Store) {
	t.Helper()
	SeedProject(t, database)
	Commit(t, database, func(tx pgx.Tx) { InsertIssue(t, tx, 1, "Rotate the signing keys") })
}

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

func BeginTransaction(t testing.TB, database *store.Store) (pgx.Tx, time.Time) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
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

func TransactionStart(t testing.TB, tx pgx.Tx) time.Time {
	t.Helper()
	var startedAt time.Time
	if err := tx.QueryRow(t.Context(), `select now()`).Scan(&startedAt); err != nil {
		t.Fatalf("read the transaction's start: %v", err)
	}
	return startedAt
}

type Written struct {
	ID       int64
	Versions int
}

func OneEach(ids ...int64) []Written {
	written := make([]Written, len(ids))
	for index, id := range ids {
		written[index] = Written{ID: id, Versions: 1}
	}
	return written
}

func WriteIssue(t Failer, database *store.Store, broker *events.Broker, n int) []Written {
	t.Helper()
	var written []Written
	Commit(t, database, func(tx pgx.Tx) { written = writeIssue(t, tx, broker, n) })
	return written
}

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
		{model.IssueClaimed.New(model.Event{IssueKey: &key}, author, model.IssueClaimEventPayload{Key: key}), 0},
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

type WrittenIssue struct {
	N                    int
	Key, Title, Artifact string
}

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

func (issue WrittenIssue) Event(eventType, title string) model.Event {
	key := issue.Key
	return model.Event{IssueKey: &key, Type: eventType, Actor: author,
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue.Key, Title: title, PrimaryArtifactID: issue.Artifact}}}
}

func (issue WrittenIssue) postEvent(eventType, id, body string) model.Event {
	return PostEvent(issue.Key, eventType, id, body, false)
}

// PostEvent is the event of a comment or a message on the issue key, whose body it holds cut or whole.
func PostEvent(key, eventType, id, body string, cut bool) model.Event {
	event := model.Event{IssueKey: &key, Type: eventType, Actor: author}
	if strings.HasPrefix(eventType, "message.") {
		event.Payload = model.MessageEventPayload{Message: model.Message{ID: id, IssueKey: &key, Body: body}, BodyTruncated: cut}
	} else {
		event.Payload = model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: &key, Body: body}, BodyTruncated: cut}
	}
	return event
}

func (issue WrittenIssue) askEvent(eventType, id, question string, answer *model.AskAnswer) model.Event {
	key := issue.Key
	ask := model.Ask{
		ID: id, IssueKey: &key, Author: author, Kind: "question", Question: question, State: "open",
		Options: []model.AskOption{{Label: "Rotate now"}, {Label: "Wait a week"}}, Answer: answer,
	}
	event := model.Event{IssueKey: &key, Type: eventType, Actor: author, Payload: model.AskEventPayload{Ask: ask}}
	switch eventType {
	case model.AskOpened.Type():
		event.Payload = model.AskOpenedEventPayload{AskEventPayload: model.AskEventPayload{Ask: ask}}
	case model.AskAnswered.Type():
		event.Payload = model.AskAnsweredEventPayload{AskEventPayload: model.AskEventPayload{Ask: ask}}
	case model.AskEdited.Type():
		event.Payload = model.AskEditEventPayload{Ask: ask}
	}
	return event
}

func (issue WrittenIssue) InsertVersion(t Failer, tx pgx.Tx, number int, markdown string) model.Event {
	t.Helper()
	issue.insertVersion(t, tx, number, markdown)
	return issue.versionEvent(number, len(markdown))
}

func (issue WrittenIssue) versionEvent(number, size int) model.Event {
	key := issue.Key
	return model.ArtifactVersion.New(model.Event{IssueKey: &key}, author, model.ArtifactVersionEventPayload{
		ArtifactID: issue.Artifact, Version: model.Version{Number: number, Size: &size}})
}

const versionSchemaVersion = 1

func (issue WrittenIssue) insertVersion(t Failer, tx pgx.Tx, number int, markdown string) {
	t.Helper()
	ids, err := versions.StoredPlanTaskIDs(markdown)
	if err != nil {
		t.Fatalf("read plan tasks for version %d of %s's primary document: %v", number, issue.Key, err)
	}
	starts, err := versions.TaskRunStartsForWrite(t.Context(), tx, issue.Artifact, number, ids, nil)
	if err != nil {
		t.Fatalf("read task run starts for version %d of %s's primary document: %v", number, issue.Key, err)
	}
	statement, args, err := versions.Insert(versions.InsertParams{
		Columns:       `artifact_id, number, authors`,
		Values:        `$1::uuid, $2, '[]'`,
		Args:          []any{issue.Artifact, number},
		Markdown:      markdown,
		SchemaVersion: versionSchemaVersion,
		TaskRunStarts: starts,
	})
	if err != nil {
		t.Fatalf("write the insert of version %d of %s's primary document: %v", number, issue.Key, err)
	}
	if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("insert version %d of %s's primary document: %v", number, issue.Key, err)
	}
	if _, err := tx.Exec(t.Context(), `
		with made as (
		  update artifact_versions set search = document_version_words(markdown)
		   where artifact_id = $1::uuid and number = $2 and search is null
		  returning search)
		update document_search d set search = made.search from made where d.artifact_id = $1::uuid and d.number = $2`,
		issue.Artifact, number); err != nil {
		t.Fatalf("make the search words of version %d of %s's primary document: %v", number, issue.Key, err)
	}
}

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

func CommitEvents(t Failer, database *store.Store, broker *events.Broker, appended ...model.Event) []int64 {
	t.Helper()
	var ids []int64
	Commit(t, database, func(tx pgx.Tx) { ids = AppendEvents(t, tx, broker, appended...) })
	return ids
}
