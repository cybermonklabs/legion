package asks

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAnswerActIsThatOfTheNewestAnswer(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, blockQuestion(seedDocument(t, database, "spec")))
	act := &model.ActorAct{
		Session: "ses_helper", SessionProven: true, TokenID: "tok-1", TokenName: "laptop",
		Scopes: []string{"asks:answer"}, Agent: model.ActAgentCommandBar, Run: "run-1",
	}
	first, second, third := followLockAt, followLockAt.Add(time.Hour), followLockAt.Add(2*time.Hour)
	given := func(words string, at time.Time, act *model.ActorAct) model.AskAnswer {
		return model.AskAnswer{User: alice.ID, Selected: []string{}, Text: &words, At: at, Act: act}
	}
	leaving := removed()
	leaving.from, leaving.change.KeepAnswer = StateAnswered, false

	for _, step := range []struct {
		name   string
		ending Ending
		want   *model.ActorAct
	}{
		{"an agent answers for the person", NowAnswered(given("The crew.", first, act), alice, nil), act},
		{"the person answers without an agent", NowReanswered(given("Everyone.", second, nil), alice, nil, Given{User: alice.ID, At: first}), nil},
		{"an agent answers for the person again", NowReanswered(given("Nobody.", third, act), alice, nil, Given{User: alice.ID, At: second}), act},
		{"the question leaves its document", leaving, nil},
		{"the question comes back with its answer", NowRestored(alice, third), act},
	} {
		settleAsk(t, database, id, step.ending)
		value, held, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, id, graphstore.TupleAnswerAct)
		if err != nil {
			t.Fatal(err)
		}
		var stated *model.ActorAct
		if held {
			if err := json.Unmarshal([]byte(value), &stated); err != nil {
				t.Fatalf("%s: the node holds the act %q: %v", step.name, value, err)
			}
		}
		if !reflect.DeepEqual(stated, step.want) {
			t.Errorf("%s: the node holds the act %+v (%q, %t), want %+v", step.name, stated, value, held, step.want)
		}
		var shown *model.ActorAct
		if answer := storedAsk(t, database, id).Answer; answer != nil {
			shown = answer.Act
		}
		if !reflect.DeepEqual(shown, step.want) {
			t.Errorf("%s: the ask reads with the act %+v, want %+v", step.name, shown, step.want)
		}
	}
}

func TestAnswerActIsReadFromTheNodeAndShownFromTheRow(t *testing.T) {
	t.Parallel()
	node, err := readNodeAnswer([]byte(`[
		{"kind": "answer_state", "to_kind": "value", "to_id": "answered"},
		{"kind": "answered_at", "to_kind": "value", "to_id": "` + AnsweredAtValue(followLockAt) + `"},
		{"kind": "answered_by", "to_kind": "person", "to_id": "alice"},
		{"kind": "answer_act", "to_kind": "value", "to_id": "{\"session\":\"ses_node\",\"session_proven\":true}"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&model.ActorAct{Session: "ses_node", SessionProven: true}); !IsAnswerKind(graphstore.TupleAnswerAct) || !reflect.DeepEqual(node.Act, want) {
		t.Errorf("the node's facts read the act %+v (an answer kind %t), want %+v", node.Act, IsAnswerKind(graphstore.TupleAnswerAct), want)
	}
	for _, row := range []*model.ActorAct{nil, {Session: "ses_row"}} {
		ask := Ask{State: StateAnswered, Answer: &model.AskAnswer{User: "alice", At: followLockAt, Act: row}}
		node.ApplyTo(&ask)
		if ask.Answer == nil || !reflect.DeepEqual(ask.Answer.Act, row) {
			t.Errorf("an ask whose row holds the act %+v reads %+v, want the row's act", row, ask.Answer)
		}
	}
	if err := new(NodeAnswer).Read(graphstore.TupleAnswerAct, "ses_node"); !errors.Is(err, ErrNodeAnswerUnreadable) {
		t.Errorf("Read(%s, an act that is no JSON) = %v, want ErrNodeAnswerUnreadable", graphstore.TupleAnswerAct, err)
	}
}
