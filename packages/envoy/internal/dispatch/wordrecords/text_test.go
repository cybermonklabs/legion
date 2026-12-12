package wordrecords

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func capturedEvent(t *testing.T, name string) store.WordRecordsEvent {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "events", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var e struct {
		ID             int64
		Type           string
		Actor, Payload json.RawMessage
		Project        *string   `json:"project_key"`
		At             time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(data, &e); err != nil {
		t.Fatal(err)
	}
	project := ""
	if e.Project != nil {
		project = *e.Project
	}
	return store.WordRecordsEvent{ID: e.ID, Type: e.Type, Actor: e.Actor, Payload: e.Payload, Project: project, CreatedAt: e.At}
}

func eventWith(t *testing.T, e store.WordRecordsEvent, actor map[string]any, changes map[string]any) store.WordRecordsEvent {
	t.Helper()
	if actor != nil {
		data, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		e.Actor = data
	}
	var p map[string]any
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		t.Fatal(err)
	}
	for k, v := range changes {
		if v == nil {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	e.Payload = data
	return e
}

func TestPersonTextsReadsWhoWroteEachText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, kind string
		person     bool
	}{
		{"comment.created", "comment", true}, {"comment.answered", "comment", false},
		{"message.created", "message", true}, {"message.answered", "message", true},
		{"ask.opened", "ask", false}, {"ask.answered", "answer", true}, {"ask.resolved", "resolution", true},
		{"artifact.approved", "review", true}, {"artifact.changes_requested", "review", true},
		{"ask.opened.restored", "", false}, {"artifact.approved.carried", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := capturedEvent(t, c.name)
			_, p, err := decodeEvent(e)
			if err != nil {
				t.Fatal(err)
			}
			kind, _ := p.textOf(e.Type)
			if kind != c.kind {
				t.Errorf("kind = %q, want %q", kind, c.kind)
			}
			got := PersonTexts(e)
			if !c.person {
				if len(got) != 0 {
					t.Errorf("not a new person text: %+v", got)
				}
				return
			}
			want := []store.WordRecordsText{{Key: "event:" + strconv.FormatInt(e.ID, 10), Person: "fixture@example.test", Kind: c.kind}}
			if !slices.Equal(got, want) {
				t.Errorf("texts = %+v, want %+v", got, want)
			}
		})
	}
	base := capturedEvent(t, "comment.created")
	for _, c := range []struct {
		name   string
		actor  map[string]any
		typed  bool
		person string
		read   bool
	}{
		{"user", map[string]any{"kind": "user", "id": " Alice@Example.COM "}, false, "alice@example.com", true},
		{"agent", map[string]any{"kind": "session", "id": "s1", "owner": "reader@example.test"}, false, "", false},
		{"acting", map[string]any{"kind": "user", "id": "alice", "act": map[string]any{"session": "s1"}}, false, "", false},
		{"typed acting", map[string]any{"kind": "user", "id": " Alice ", "act": map[string]any{"session": "s1"}}, true, "alice", true},
		{"typed owner", map[string]any{"kind": "session", "id": "s1", "owner": " Owner@Example.test "}, true, "owner@example.test", true},
		{"typed unknown", map[string]any{"kind": "session", "id": "s1"}, true, "", true},
		{"system", map[string]any{"kind": "system", "id": "dispatch"}, true, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := eventWith(t, base, c.actor, map[string]any{"person_typed": c.typed})
			got := PersonTexts(e)
			if !c.read {
				if len(got) != 0 {
					t.Errorf("texts = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].Person != c.person {
				t.Errorf("texts = %+v, want owner %q", got, c.person)
			}
		})
	}
	user := map[string]any{"kind": "user", "id": "alice"}
	for _, kind := range []string{"declined", "retracted", "resolved"} {
		e := eventWith(t, capturedEvent(t, "ask.resolved"), user, map[string]any{"resolution": map[string]any{"kind": kind, "reason": "What is a lane?"}})
		if len(PersonTexts(e)) != 1 {
			t.Errorf("lost %s reason", kind)
		}
	}
	for _, c := range []struct {
		name  string
		event store.WordRecordsEvent
	}{
		{"empty", eventWith(t, base, user, map[string]any{"body": "  "})},
		{"option answer", eventWith(t, capturedEvent(t, "ask.answered"), user, map[string]any{"answer": map[string]any{"selected": []string{"A"}}})},
		{"approval ask", eventWith(t, capturedEvent(t, "ask.opened"), user, map[string]any{"kind": "approval"})},
		{"restored answer", eventWith(t, capturedEvent(t, "ask.answered"), user, map[string]any{"restored": true})},
		{"system resolution", eventWith(t, capturedEvent(t, "ask.resolved"), user, map[string]any{"resolution": map[string]any{"kind": "superseded", "reason": "reason"}})},
	} {
		if got := PersonTexts(c.event); len(got) != 0 {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	literal := "Carried forward from the approval of version 1: this version's text is that version's, unchanged."
	e := eventWith(t, capturedEvent(t, "artifact.approved"), user, map[string]any{"reason": literal})
	if len(PersonTexts(e)) != 1 {
		t.Error("a person's literal carry sentence was excluded")
	}
	e = eventWith(t, e, nil, map[string]any{"carries_version": nil})
	if len(PersonTexts(e)) != 1 {
		t.Error("an old event's reason alone identified a carry")
	}
	e.Carried = true
	if len(PersonTexts(e)) != 0 {
		t.Error("a historical approval with the stored carry mark was read")
	}
	broadcast := eventWith(t, capturedEvent(t, "message.created"), user, map[string]any{"broadcast_id": "one-broadcast", "target": "session:recipient"})
	copy := broadcast
	copy.ID++
	if a, b := PersonTexts(broadcast), PersonTexts(copy); len(a) != 1 || !slices.Equal(a, b) || a[0].Key != "broadcast:one-broadcast" {
		t.Errorf("broadcast copies = %+v / %+v", a, b)
	}
}

func TestMalformedRecognizedEventsRemainRetryable(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		actor, payload string
		person         string
	}{
		{"bad payload", `{"kind":"user","id":" Alice "}`, `{"body":12}`, "alice"},
		{"unknown actor", `[]`, `{"body":"text"}`, ""},
		{"null payload", `{"kind":"user","id":"alice"}`, `null`, "alice"},
	} {
		e := store.WordRecordsEvent{ID: 42, Type: "comment.created", Actor: json.RawMessage(c.actor), Payload: json.RawMessage(c.payload)}
		got := PersonTexts(e)
		if len(got) != 1 || got[0].Key != "event:42" || got[0].DecodeError == "" || got[0].Person != c.person {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func TestCapturedEventsKeepTheirReplyReferences(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, prefix string }{
		{"comment.answered", "comment:"}, {"message.answered", "message:"}, {"ask.answered", "ask:"},
		{"ask.resolved", "ask:"}, {"artifact.approved", "version:"}, {"artifact.changes_requested", "version:"},
	} {
		e := capturedEvent(t, c.name)
		_, p, err := decodeEvent(e)
		if err != nil {
			t.Fatal(err)
		}
		if ref := parentOf(e.Type, p); len(ref) <= len(c.prefix) || ref[:len(c.prefix)] != c.prefix {
			t.Errorf("%s: parent %q, want %s", c.name, ref, c.prefix)
		}
	}
}
