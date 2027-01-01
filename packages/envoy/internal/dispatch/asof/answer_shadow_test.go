package asof_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheAnswerAndTheResolutionAtACutAreThoseOfTheNewestEventBeforeIt(t *testing.T) {
	w := newWorld(t)
	made := when(t, "2026-11-10T09:00:00Z")
	w.project("ASOF", "carol", made.Add(-time.Hour))
	issue := newIssue("ASOF-1", "ASOF", 1, "Answers", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	const answered, resolved = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"
	for _, id := range []string{answered, resolved} {
		w.exec(`insert into asks (id, issue_key, author, question, created_at) values ($1, $2, $3, 'Ship it?', $4)`, id, issue.Key, w.encode(alice), made)
	}
	record := func(id, event, at, state string, answer *model.AskAnswer, resolution *model.AskResolution) {
		w.event(issueOwned(issue.Key), event, alice, model.NewAskEventPayload(model.Ask{
			ID: id, IssueKey: &issue.Key, Author: alice, Kind: "question", Question: "Ship it?", State: state, CreatedAt: made, Answer: answer, Resolution: resolution,
		}, model.ReferenceChanges{}, ""), when(t, at))
	}
	first := model.AskAnswer{User: "alice", Selected: []string{"yes"}, At: when(t, "2026-11-10T09:10:00.123456789Z"), Act: &model.ActorAct{Session: "ses_helper"}}
	second := model.AskAnswer{User: "alice", Selected: []string{}, Text: new("No."), At: when(t, "2026-11-10T09:20:00.000000001Z")}
	closed := model.AskResolution{Kind: model.AskResolutionWithdrawn, Reason: "The issue closed.", Actor: alice, At: when(t, "2026-11-10T09:10:00.987654321Z")}
	declined := model.AskResolution{Kind: model.AskResolutionDeclined, Reason: "Not now.", Actor: alice, At: when(t, "2026-11-10T09:30:00.5Z")}
	record(answered, "ask.opened", "2026-11-10T09:00:00Z", "open", nil, nil)
	record(resolved, "ask.opened", "2026-11-10T09:00:00Z", "open", nil, nil)
	record(answered, "ask.answered", "2026-11-10T09:10:01Z", "answered", &first, nil)
	record(resolved, "ask.resolved", "2026-11-10T09:10:01Z", "resolved", nil, &closed)
	record(answered, "ask.answered", "2026-11-10T09:20:01Z", "answered", &second, nil)
	record(resolved, "ask.opened", "2026-11-10T09:20:01Z", "open", nil, nil)
	record(resolved, "ask.resolved", "2026-11-10T09:30:01Z", "resolved", nil, &declined)

	type held struct {
		answer     *model.AskAnswer
		resolution *model.AskResolution
	}
	for _, at := range []struct {
		cut                string
		answered, resolved held
	}{
		{"2026-11-10T09:05:00Z", held{}, held{}},
		{"2026-11-10T09:15:00Z", held{answer: &first}, held{resolution: &closed}},
		{"2026-11-10T09:25:00Z", held{answer: &second}, held{}},
		{"2026-11-10T09:35:00Z", held{answer: &second}, held{resolution: &declined}},
	} {
		rows, err := w.database.Pool.Query(atCut(t, at.cut), `
			select held.ask_id::text, held.answer::text, held.resolution::text, a.answer::text as row_answer, a.resolution::text as row_resolution
			from ask_answers held join asks a on a.id = held.ask_id order by held.ask_id`)
		read := scanAll(t, rows, err)
		if len(read) != 2 {
			t.Fatalf("at %s ask_answers gives %v, want the two questions", at.cut, read)
		}
		for index, want := range []held{at.answered, at.resolved} {
			if answer := textOf(read[index]["answer"]); canonicalJSON(t, answer) != canonicalJSON(t, jsonOrNull(t, want.answer)) || answer != textOf(read[index]["row_answer"]) {
				t.Errorf("at %s question %v has the answer %s, want %s, and its row says %v", at.cut, read[index]["ask_id"], answer, jsonOrNull(t, want.answer), read[index]["row_answer"])
			}
			if resolution := textOf(read[index]["resolution"]); canonicalJSON(t, resolution) != canonicalJSON(t, jsonOrNull(t, want.resolution)) || resolution != textOf(read[index]["row_resolution"]) {
				t.Errorf("at %s question %v has the resolution %s, want %s, and its row says %v", at.cut, read[index]["ask_id"], resolution, jsonOrNull(t, want.resolution), read[index]["row_resolution"])
			}
		}
	}
	if rows, err := w.database.Pool.Query(atCut(t, "2026-11-10T08:59:00Z"), `select ask_id from ask_answers`); len(scanAll(t, rows, err)) != 0 {
		t.Errorf("before the questions opened, ask_answers gives a row")
	}
}

func textOf(value any) string {
	if text, held := value.(string); held {
		return text
	}
	return "null"
}

func jsonOrNull(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func canonicalJSON(t *testing.T, text string) string {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return jsonOrNull(t, value)
}
