package asks

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var (
	alice  = model.Actor{Kind: "user", ID: "alice"}
	worker = model.Actor{Kind: "session", ID: "worker"}
)

type transaction struct {
	*testing.T
	tx     pgx.Tx
	writes *writequeue.Writes
	unsent *Unsent
	lock   store.OwnerLock
}

func begin(t *testing.T, database *store.Store) transaction {
	t.Helper()
	x := beginWithoutLock(t, database)
	x.lock = holdOwner(t, x.tx, store.IssueOwner("FLOCK-1"))
	return x
}

func beginWithoutLock(t *testing.T, database *store.Store) transaction {
	t.Helper()
	tx := beginLocked(t, database)
	writes := writequeue.New(tx, writequeue.Hooks{})
	return transaction{T: t, tx: tx, writes: writes, unsent: NewUnsent(writes, text.Origins{})}
}

func (x transaction) wrote(ask Ask, event *Event, err error) Ask {
	x.Helper()
	if err != nil {
		x.Fatalf("write an ask: %v", err)
	}
	if err := x.writes.Queue(func(b *store.WriteBatch) error {
		return event.Append(b, events.NewBroker(), func(model.Event) {})
	}); err != nil {
		x.Fatalf("queue the event %s: %v", event.Event.Type, err)
	}
	return ask
}

func (x transaction) commit() {
	x.Helper()
	if err := x.writes.Commit(context.Background()); err != nil {
		x.Fatalf("commit: %v", err)
	}
}

func seedIssues(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('FLOCK', 'Follow lock order', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('FLOCK-1', 'FLOCK', 1, 'The follows', '{"kind":"user","id":"alice"}', 'n'),
			('FLOCK-2', 'FLOCK', 2, 'The rest', '{"kind":"user","id":"alice"}', 'o');
	`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
}

func seedDocument(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('FLOCK-1', 'FLOCK', $1, $1, 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`, slug).Scan(&id); err != nil {
		t.Fatalf("seed the document %s: %v", slug, err)
	}
	return id
}

func question(words string) New {
	return New{
		IssueKey: new("FLOCK-1"), Author: worker, Kind: "question", Question: words,
		Options: []model.AskOption{{Label: "Yes"}, {Label: "No"}}, Urgency: "normal",
	}
}

func blockQuestion(document string) New {
	ask := question("Who follows?")
	ask.Block = &Block{ID: "who", Document: model.AskBlockArtifact{ID: document, Slug: "spec"}}
	return ask
}

func request(documents ...model.AskApprovalDocument) New {
	ask := question(ApprovalQuestion(documents, ""))
	ask.Kind, ask.Options = "approval", []model.AskOption{{Label: "Approve"}, {Label: "Request changes"}}
	ask.Approval = &model.AskApproval{Documents: documents}
	return ask
}

func seedAsk(t *testing.T, database *store.Store, ask New) string {
	t.Helper()
	x := begin(t, database)
	opened := x.wrote(Open(context.Background(), x.unsent, x.lock, ask))
	x.commit()
	return opened.ID
}

func settleAsk(t *testing.T, database *store.Store, id string, ending Ending) {
	t.Helper()
	x := begin(t, database)
	x.wrote(Settle(context.Background(), x.unsent, x.lock, id, ending))
	x.commit()
}

func storedAsk(t *testing.T, database *store.Store, id string) Ask {
	t.Helper()
	x := begin(t, database)
	defer x.tx.Rollback(context.Background())
	stored, err := Locked(context.Background(), x.unsent, x.lock, id)
	if err != nil {
		t.Fatalf("read ask %s: %v", id, err)
	}
	return stored.Ask
}

func requireStored(t *testing.T, database *store.Store, returned Ask) {
	t.Helper()
	encode := func(ask Ask) string {
		ask = known{ask: ask}.bare()
		ask.OpenedEventID, ask.CreatedAt = nil, ask.CreatedAt.UTC()
		encoded, err := json.Marshal(ask.Wire())
		if err != nil {
			t.Fatalf("encode ask %s: %v", ask.ID, err)
		}
		return string(encoded)
	}
	if got, want := encode(storedAsk(t, database, returned.ID)), encode(returned); got != want {
		t.Errorf("the tables hold\n%s\nand the write returned\n%s", got, want)
	}
}

func eventTypes(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select type from events where payload->>'id' = $1 order by id`, id)
	if err != nil {
		t.Fatalf("read the events of ask %s: %v", id, err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the events of ask %s: %v", id, err)
	}
	return types
}

func requireLastPayload(t *testing.T, database *store.Store, left Ask, beside []string) {
	t.Helper()
	var event model.Event
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select type, payload from events where payload->>'id' = $1 order by id desc limit 1`, left.ID).Scan(&event.Type, &raw); err != nil {
		t.Fatalf("read the last event of ask %s: %v", left.ID, err)
	}
	var err error
	if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
		t.Fatalf("decode the %s of ask %s: %v", event.Type, left.ID, err)
	}
	carried, _ := model.AskOf(event)
	carried.OpenedEventID, left.OpenedEventID = nil, nil
	got, err := json.Marshal(carried)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(left.Wire())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the %s carries the ask\n%s\nand the write returned\n%s", event.Type, got, want)
	}
	var held []string
	for _, name := range []string{"named_targets", "previous_answer", "quiet", "restored"} {
		if _, present := model.StoredPayloadMembers(event.Payload)[name]; present {
			held = append(held, name)
		}
	}
	if !slices.Equal(held, beside) {
		t.Errorf("the %s holds %q beside the ask, want %q", event.Type, held, beside)
	}
}

func statedAnswer(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	var facts []struct {
		Kind string `json:"kind"`
		To   string `json:"to_id"`
	}
	if err := database.Pool.QueryRow(context.Background(), `select `+askrows.NodeAnswerColumn("a")+` from asks a where a.id = $1`, id).Scan(&facts); err != nil {
		t.Fatalf("read the node of ask %s: %v", id, err)
	}
	stated := make([]string, len(facts))
	for index, fact := range facts {
		stated[index] = fact.Kind + "=" + fact.To
	}
	return stated
}

func written(t *testing.T, database *store.Store) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
			'followers', (select jsonb_agg(to_jsonb(f) order by f.ask_id, f.session_id) from ask_followers f),
			'references', (select jsonb_agg(to_jsonb(r) order by r.from_id, r.to_kind, r.to_id) from refs r),
			'nodes', (select jsonb_agg(to_jsonb(n) order by n.kind, n.id) from graph_nodes n),
			'facts', (select jsonb_agg(to_jsonb(f) order by f.seq) from graph_tuples f),
			'events', (select jsonb_agg(e.type order by e.id) from events e))::text
	`).Scan(&rows); err != nil {
		t.Fatalf("read the written rows: %v", err)
	}
	return rows
}
