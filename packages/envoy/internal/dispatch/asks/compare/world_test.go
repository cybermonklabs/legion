package compare

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/askstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	dana    = "dana@example.com"
	sam     = "sam@example.com"
	session = "asking-session"
)

var (
	noon     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	asker    = model.Actor{Kind: "session", ID: session}
	everyone = model.Viewer{Person: sam, Open: true, Sees: []string{"DEMO", "OTHER"}}
	byAgent  = &model.ActorAct{Session: "another-session"}
)

type finderFunc func(ctx context.Context, sought Sought) ([]string, error)

func (f finderFunc) Vectors(context.Context, Sought) ([][]float32, error) { return nil, nil }

func (f finderFunc) Nearest(ctx context.Context, sought Sought, _ [][]float32) ([]string, string, error) {
	ids, err := f(ctx, sought)
	return ids, "as the finder reads", err
}

type embeddingFinder struct {
	finderFunc
	embed func() error
}

func (f embeddingFinder) Vectors(context.Context, Sought) ([][]float32, error) { return nil, f.embed() }

type judgeFunc func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error)

func (f judgeFunc) Settling(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
	return f(ctx, question, earlier)
}

func finds(ids ...string) finderFunc {
	return func(context.Context, Sought) ([]string, error) { return ids, nil }
}

func names(indexes ...int) judgeFunc {
	return func(context.Context, Question, []Earlier) (Judgment, error) {
		return Judgment{Named: indexes, Model: "a-model", Prompt: "0123456789ab"}, nil
	}
}

type world struct {
	*testing.T
	*Comparisons
	database *store.Store
	clock    *clocktest.Fake
	lines    *bytes.Buffer
	lifetime context.Context
}

func newWorld(t *testing.T) *world {
	t.Helper()
	database := storetest.Open(t)
	w := &world{T: t, database: database, clock: clocktest.New(noon), lines: new(bytes.Buffer), lifetime: context.Background()}
	w.Comparisons = &Comparisons{
		Pool: database.Pool, Turns: semaphore.NewWeighted(32), Clock: w.clock, Build: "abc123",
		Log: slog.New(slog.NewJSONHandler(w.lines, nil)),
	}
	w.exec(`
		insert into projects (key, name, default_assignee) values ('DEMO', 'A demonstration', 'dana@example.com'), ('OTHER', 'Another', 'dana@example.com');
		insert into issues (key, project_key, number, title, assignee, created_by, rank) values
			('DEMO-40', 'DEMO', 40, 'The earlier work', null, '{"kind":"user","id":"dana@example.com"}', 'n'),
			('DEMO-41', 'DEMO', 41, 'The new work', 'sam@example.com', '{"kind":"user","id":"dana@example.com"}', 'o'),
			('OTHER-1', 'OTHER', 1, 'The other work', null, '{"kind":"user","id":"dana@example.com"}', 'n')`)
	return w
}

func (w *world) exec(statement string, args ...any) {
	w.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), statement, args...); err != nil {
		w.Fatalf("%s: %v", statement, err)
	}
}

func (w *world) document(slug string) string {
	w.Helper()
	var id string
	if err := w.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (project_key, slug, name, kind, created_by) values ('DEMO', $1, 'A document', 'doc', '{"kind":"user","id":"dana@example.com"}')
		returning id::text`, slug).Scan(&id); err != nil {
		w.Fatal(err)
	}
	return id
}

func (w *world) begin() store.Tx {
	w.Helper()
	tx, err := w.database.Pool.Begin(context.Background())
	if err != nil {
		w.Fatal(err)
	}
	testcleanup.Add(w.T, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (w *world) commit(tx store.Tx) {
	w.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		w.Fatal(err)
	}
}

type earlierAsk struct {
	document string
	question string
	options  []model.AskOption
	selected []string
	text     string
	act      *model.ActorAct
}

func (w *world) answered(e earlierAsk) string {
	w.Helper()
	ctx := context.Background()
	tx := w.begin()
	ask := asks.New{
		At: noon.Add(-48 * time.Hour), Author: model.Actor{Kind: "session", ID: "earlier-session"}, Kind: "question",
		Question: e.question, Options: e.options, Urgency: "normal",
	}
	if e.document != "" {
		ask.ArtifactID = &e.document
	} else {
		ask.IssueKey = new("DEMO-40")
	}
	lock, err := store.HoldOwner(ctx, tx, *store.OwnerOf(ask.IssueKey, ask.ArtifactID))
	if err != nil {
		w.Fatal(err)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	opened, event, err := asks.Open(ctx, asks.NewUnsent(writes, text.Origins{}), lock, ask)
	if err != nil {
		w.Fatal(err)
	}
	if err := writes.Queue(func(b *store.WriteBatch) error {
		return event.Append(b, events.NewBroker(), func(model.Event) {})
	}); err != nil {
		w.Fatal(err)
	}
	if err := writes.Commit(ctx); err != nil {
		w.Fatal(err)
	}
	answer := model.AskAnswer{User: dana, Selected: e.selected, At: noon.Add(-24 * time.Hour), Act: e.act}
	if e.text != "" {
		answer.Text = &e.text
	}
	w.settle(opened.ID, asks.Answered(answer))
	return opened.ID
}

func (w *world) settle(ask string, change asks.Change) {
	w.Helper()
	tx := w.begin()
	change.Who, change.At = model.Actor{Kind: "user", ID: dana}, noon
	if _, err := askstest.SettleAtOnce(context.Background(), tx, ask, change); err != nil {
		w.Fatal(err)
	}
	w.commit(tx)
}

func (w *world) reopen(ask string) {
	w.Helper()
	w.settle(ask, asks.Reopened())
}

func (w *world) own() string {
	w.Helper()
	return w.answered(earlierAsk{question: "May I push the branch?", text: "Yes, always."})
}

func (w *world) agents() string {
	w.Helper()
	return w.answered(earlierAsk{question: "May I push the tag?", text: "Yes.", act: byAgent})
}

func sees(viewer model.Viewer) func(context.Context) (now model.Viewer, refusal, err error) {
	return func(context.Context) (model.Viewer, error, error) { return viewer, nil, nil }
}

func (w *world) question() New {
	return New{
		ID: uuid.NewString(), Started: w.clock.Now(), Who: asker, Project: "DEMO", IssueKey: new("DEMO-41"),
		Question: "May I push it with password: hunter2hunter2?", Viewer: everyone, ViewerNow: sees(everyone),
	}
}

func (w *world) compare(q New) Verdict {
	w.Helper()
	verdict, err := w.Compare(context.Background(), w.lifetime, q)
	if err != nil {
		w.Fatal(err)
	}
	if verdict.ID != q.ID {
		w.Errorf("the verdict %+v names another comparison than %s", verdict, q.ID)
	}
	return verdict
}

func (w *world) compared() string {
	w.Helper()
	return w.compare(w.question()).ID
}

func (w *world) create(tie Tie) *Tied {
	w.Helper()
	tx := w.begin()
	tied := w.tie(tx, tie)
	w.commit(tx)
	w.LogTied(context.Background(), tied)
	return tied
}

func inDemo(context.Context, store.Tx) (string, error) { return "DEMO", nil }

func (w *world) tie(tx store.Tx, tie Tie) *Tied {
	w.Helper()
	if tie.Who.ID == "" {
		tie.Who = asker
	}
	tie.Project = inDemo
	if tie.IssueKey == nil && tie.ArtifactID == nil {
		tie.IssueKey = new("DEMO-41")
	}
	tied, err := w.TieToAsk(context.Background(), tx, tie)
	if err != nil {
		w.Fatal(err)
	}
	return tied
}

type stored struct {
	Actor, Outcome, Reason, Question, Ask, Refusal string
	Unknown, ByAgent                               bool
}

func (w *world) row(id string) stored {
	w.Helper()
	var r stored
	if err := w.database.Pool.QueryRow(context.Background(), `
		select actor_id, outcome, coalesce(reason, ''), coalesce(detail ->> 'question', ''), coalesce(detail ->> 'ask', ''),
			coalesce(detail ->> 'refusal', ''), detail ? 'refusal_unknown', coalesce((detail ->> 'by_agent')::boolean, false)
		from near_copy_checks where id = $1 and kind = 'ask' and actor_kind = 'session'`, id).
		Scan(&r.Actor, &r.Outcome, &r.Reason, &r.Question, &r.Ask, &r.Refusal, &r.Unknown, &r.ByAgent); err != nil {
		w.Fatalf("read the row %s: %v", id, err)
	}
	return r
}

func (w *world) rows() int {
	w.Helper()
	var count int
	if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from near_copy_checks`).Scan(&count); err != nil {
		w.Fatal(err)
	}
	return count
}

type logged struct{ Level, Msg, ID, Outcome, Reason, Error string }

func (w *world) said(id string, say func(logged) string) string {
	w.Helper()
	var said []string
	for _, line := range strings.Split(strings.TrimSpace(w.lines.String()), "\n") {
		var fields logged
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			w.Fatalf("the log line %s: %v", line, err)
		}
		if words := say(fields); fields.ID == id && words != "" {
			said = append(said, words)
		}
	}
	return strings.Join(said, ", ")
}

func (w *world) outcomes(id string) string {
	w.Helper()
	return w.said(id, func(line logged) string {
		if line.Msg != "dispatch: ask comparison" {
			return ""
		}
		return strings.TrimSpace(line.Outcome + " " + line.Reason)
	})
}

func (w *world) warnings(id string) string {
	w.Helper()
	return w.said(id, func(line logged) string {
		if line.Level != "WARN" {
			return ""
		}
		return line.Msg + ": " + line.Reason + ": " + line.Error
	})
}
