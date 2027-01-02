package events

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACallerFindsTheOpeningEventOfAnAskThroughItsIndex(t *testing.T) {
	t.Parallel()
	const (
		answered = "00000000-0000-4000-8000-000000000001"
		unopened = "00000000-0000-4000-8000-000000000002"
		hidden   = "00000000-0000-4000-8000-000000000003"
	)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
			('OWN', 'Own', 'alice', 'public'), ('HID', 'Hidden', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('OWN-1', 'OWN', 1, 'Own', '{"kind":"user","id":"alice"}', 'n'),
			('HID-1', 'HID', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'n');
		insert into asks (id, issue_key, author, question) values
			('`+answered+`', 'OWN-1', '{"kind":"user","id":"alice"}', 'Answered?'),
			('`+unopened+`', 'OWN-1', '{"kind":"user","id":"alice"}', 'Without an event?'),
			('`+hidden+`', 'HID-1', '{"kind":"user","id":"alice"}', 'Hidden?');
		insert into events (id, issue_key, seq, type, actor, payload, notify) overriding system value values
			(101, 'OWN-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+answered+`"}', false),
			(102, 'OWN-1', 2, 'ask.opened', '{"kind":"user","id":"alice"}', '{"id":"`+answered+`"}', false),
			(103, 'OWN-1', 3, 'ask.answered', '{"kind":"user","id":"alice"}', '{"id":"`+answered+`"}', false),
			(104, 'HID-1', 1, 'ask.opened', '{"kind":"user","id":"alice"}', '{"id":"`+hidden+`"}', false)
	`); err != nil {
		t.Fatalf("seed the asks: %v", err)
	}
	request := storetest.Request(t, database).Pool
	ctx, sent := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"OWN"}}))

	type opening struct {
		event  int64
		exists bool
	}
	beside := map[string]opening{}
	rows, err := request.Query(ctx, `select a.id::text, coalesce(`+AskOpenedEventIDSQL(ctx)+`, 0), `+AskOpenedEventExistsSQL+`
		from asks a where a.issue_key = any($1)`, []string{"OWN-1", "HID-1"})
	if err != nil {
		t.Fatalf("read the openings beside the asks: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var of opening
		if err := rows.Scan(&id, &of.event, &of.exists); err != nil {
			t.Fatal(err)
		}
		beside[id] = of
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := (map[string]opening{answered: {102, true}, unopened: {}}); !maps.Equal(beside, want) {
		t.Errorf("beside their asks the openings are %v, want %v", beside, want)
	}

	listed, err := OpenedEventIDs(ctx, request, []string{answered, unopened, hidden})
	if err != nil {
		t.Fatalf("list the openings: %v", err)
	}
	if want := (map[string]int64{answered: 102}); !maps.Equal(listed, want) {
		t.Errorf("the listed openings are %v, want %v", listed, want)
	}

	for _, fault := range sent.LostIndexes(t) {
		provedByTheCatalogue := fault.Function != ""
		if !provedByTheCatalogue {
			t.Error(fault)
		}
	}
}
