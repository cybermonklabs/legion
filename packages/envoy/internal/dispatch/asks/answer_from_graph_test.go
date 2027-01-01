package asks

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const clearAnswersOfRows = `
	alter table asks drop constraint asks_answer_state_check, drop constraint asks_resolution_state_check;
	alter table asks disable trigger user;
	update asks set answer = null, resolution = null;
	alter table asks enable trigger user`

func TestAnswerFromTheGraph(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	at := time.Date(2026, 12, 30, 10, 11, 12, 123456789, time.UTC)
	given := model.AskAnswer{User: alice.ID, Selected: []string{"Yes", "No"}, Text: new("A <b> & \"c\"."), At: at, Act: &model.ActorAct{
		Session: "ses_helper", SessionProven: true, TokenID: "tok-1", TokenName: "laptop",
		Scopes: []string{"asks:answer"}, Agent: model.ActAgentCommandBar, Run: "run-1",
	}}
	changed := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("Nobody."), At: at.Add(time.Nanosecond)}
	declined := Resolution(model.AskResolutionDeclined, "Not now.", alice, at)
	closed := Resolution(model.AskResolutionWithdrawn, "The issue closed.", alice, at)

	type settled struct {
		name       string
		endings    []Ending
		state      string
		answer     *model.AskAnswer
		resolution *model.AskResolution
	}
	cases := []settled{
		{"an open question", nil, StateOpen, nil, nil},
		{"a question that an agent answered", []Ending{NowAnswered(given, alice, nil)}, StateAnswered, &given, nil},
		{"a question whose answer changed", []Ending{NowAnswered(given, alice, nil), NowReanswered(changed, alice, nil, Given{User: alice.ID, At: at})}, StateAnswered, &changed, nil},
		{"a declined question", []Ending{NowResolved(declined)}, StateResolved, nil, &declined},
		{"a question of a closed issue", []Ending{NowWithdrawn(closed)}, StateResolved, nil, &closed},
		{"a reopened question", []Ending{NowWithdrawn(closed), NowReopened(alice, at)}, StateOpen, nil, nil},
	}
	var ids []string
	want := map[string]settled{}
	for _, each := range cases {
		ask := blockQuestion(document)
		ask.Block.ID = "b" + string(rune('0'+len(ids)))
		id := seedAsk(t, database, ask)
		for _, ending := range each.endings {
			settleAsk(t, database, id, ending)
		}
		ids, want[id] = append(ids, id), each
	}
	if _, err := database.Pool.Exec(ctx, clearAnswersOfRows); err != nil {
		t.Fatalf("clear the answers of the rows: %v", err)
	}

	reads := NewReads(database.Pool, Settings{})
	listed := func(state string) func() ([]Ask, error) {
		return func() ([]Ask, error) {
			answer, err := reads.Read(ctx, Reader{Who: alice}, OfIssue("FLOCK-1", state, nil))
			read := make([]Ask, len(answer.Asks))
			for index, shown := range answer.Asks {
				read[index] = shown.Ask
				if given := shown.Ask.Answer; given != nil {
					stored := *given
					stored.ID = ""
					read[index].Answer = &stored
				}
			}
			return read, err
		}
	}
	for _, list := range []struct {
		name  string
		holds func(settled) bool
		read  func() ([]Ask, error)
	}{
		{"one stored question at a time", nil, func() (read []Ask, err error) {
			for _, id := range ids {
				stored, err := StoredUnchecked(ctx, database.Pool, id)
				if err != nil {
					return nil, err
				}
				read = append(read, stored.Ask)
			}
			return read, nil
		}},
		{"what a change of a question starts from", nil, func() (read []Ask, err error) {
			for _, id := range ids {
				held, err := readHeldAnswer(ctx, database.Pool, id, false)
				if err != nil {
					return nil, err
				}
				read = append(read, Ask{ID: id, State: held.state, Answer: held.answer, Resolution: held.resolution})
			}
			return read, nil
		}},
		{"the questions of a document's blocks", nil, func() (read []Ask, err error) {
			of, err := InBlocksUnchecked(ctx, database.Pool, document, nil)
			for _, ask := range of {
				read = append(read, ask)
			}
			return read, err
		}},
		{"how questions ended", nil, func() (read []Ask, err error) {
			b := &pgx.Batch{}
			QueueEndings(b, ids, alice, model.Viewer{All: true}, func(ended Ended) { read = append(read, ended.Ask) })
			return read, database.Pool.SendBatch(ctx, b).Close()
		}},
		{"the questions of an issue", nil, listed("all")},
		{"the open questions of an issue", func(each settled) bool { return each.state == StateOpen }, listed(StateOpen)},
		{"the answered questions of an issue", func(each settled) bool { return each.state == StateAnswered }, listed(StateAnswered)},
		{"the resolved questions of an issue", func(each settled) bool { return each.state == StateResolved }, listed(StateResolved)},
		{"the questions that a reopen of the issue opens", func(each settled) bool { return each.resolution == &closed }, func() (read []Ask, err error) {
			x := begin(t, database)
			defer x.tx.Rollback(ctx)
			stored, err := WithdrawnOfIssue(ctx, x.unsent, x.lock, "FLOCK-1")
			for _, each := range stored {
				read = append(read, each.Ask)
			}
			return read, err
		}},
	} {
		t.Run(list.name, func(t *testing.T) {
			read, err := list.read()
			if err != nil {
				t.Fatal(err)
			}
			for _, ask := range read {
				if each := want[ask.ID]; ask.State != each.state || !reflect.DeepEqual(ask.Answer, each.answer) || !reflect.DeepEqual(ask.Resolution, each.resolution) {
					t.Errorf("%s reads\n%s\nwant\n%s", each.name, answerJSON(t, ask), answerJSON(t, Ask{ID: ask.ID, State: each.state, Answer: each.answer, Resolution: each.resolution}))
				}
			}
			for _, id := range ids {
				held := slices.ContainsFunc(read, func(ask Ask) bool { return ask.ID == id })
				if holds := list.holds == nil || list.holds(want[id]); held != holds {
					t.Errorf("the read holds %s: %t, want %t", want[id].name, held, holds)
				}
			}
		})
	}
}

func answerJSON(t *testing.T, ask Ask) string {
	t.Helper()
	encoded, err := json.Marshal(struct {
		State      string
		Answer     *model.AskAnswer
		Resolution *model.AskResolution
	}{ask.State, ask.Answer, ask.Resolution})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
