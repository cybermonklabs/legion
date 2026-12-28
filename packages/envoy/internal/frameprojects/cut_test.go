package frameprojects

import (
	"bytes"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/roleframe"
)

func only(project string) Reader {
	return Reader{Sees: func(asked string) bool { return asked == project }}
}

func TestACutLeavesTheTextForTheNextReader(t *testing.T) {
	t.Parallel()
	event := issueEvent("issue.updated", `"issue_key":"ACME-1",`, `{"blocked_by":["PRIV-2","ACME-3"]}`)
	data := stored(t, lane, "dispatch", event)
	twice := append(bytes.TrimSuffix(bytes.Clone(data), []byte("}")), `,"x":1,"X":2}`...)

	failing := Read(twice)
	for try := range 2 {
		if shown, err := failing.Cut(only("ACME")); !errors.Is(err, roleframe.ErrAmbiguousKey) || shown != nil {
			t.Errorf("try %d of a cut that fails: %s, %v, want no text and an ambiguous key", try+1, shown, err)
		}
	}

	text := Read(data)
	for try := range 2 {
		shown, err := text.Cut(only("ACME"))
		if err != nil || bytes.Contains(shown, []byte("PRIV-2")) || !bytes.Contains(shown, []byte("ACME-3")) {
			t.Errorf("cut %d for a reader without PRIV: %s, %v", try+1, shown, err)
		}
	}
	if shown, err := text.Cut(Reader{Sees: func(string) bool { return true }}); err != nil || !bytes.Equal(shown, data) {
		t.Errorf("a reader of every project gets %s, %v, want the text itself", shown, err)
	}
	quoted := stored(t, lane, "agent", event)
	if shown, err := Read(quoted).Cut(only("ACME")); err != nil || !bytes.Equal(shown, quoted) {
		t.Errorf("an agent's message that quotes an event is shown as %s, %v, want the text itself", shown, err)
	}
	if shown, err := Read(stored(t, lane, "dispatch", "no event")).Cut(only("ACME")); !errors.Is(err, ErrDispatchProjectUnread) || shown != nil {
		t.Errorf("a Dispatch message of no known project is shown as %s, %v, want an error", shown, err)
	}
}

func TestOnlyADispatchEventLosesTheListenersFields(t *testing.T) {
	t.Parallel()
	for _, event := range []struct{ kind, stored, shown string }{
		{"role.undelivered", `{"event_id":7,"event_projects":["PRIV"],"role":"reviewer"}`, `{"event_id":7,"role":"reviewer"}`},
		{"comment.created", `{"body":"See it.","references_changed":[{"kind":"ask","id":"a","project":"ACME"}],"project_key":"ACME"}`,
			`{"body":"See it.","references_changed":[{"kind":"ask","id":"a"}],"project_key":"ACME"}`},
		{"comment.created", `{"body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"}]}`,
			`{"body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"}]}`},
	} {
		whole := issueEvent(event.kind, `"issue_key":"ACME-1",`, event.stored)
		want := stored(t, lane, "dispatch", issueEvent(event.kind, `"issue_key":"ACME-1",`, event.shown))
		if shown, err := WithoutListenerFields(stored(t, lane, "dispatch", whole)); err != nil || !bytes.Equal(shown, want) {
			t.Errorf("a %s is shown as %s, %v, want %s", event.kind, shown, err, want)
		}
		quoted := stored(t, lane, "agent", whole)
		if shown, err := WithoutListenerFields(quoted); err != nil || !bytes.Equal(shown, quoted) {
			t.Errorf("an agent's message that quotes a %s is shown as %s, %v, want the text itself", event.kind, shown, err)
		}
	}
}

func TestAReaderWhoLeavesAnUnknownQuoteStillGetsNoCountOfAHiddenProject(t *testing.T) {
	t.Parallel()
	data := stored(t, lane, "dispatch", issueEvent("comment.created", `"issue_key":"ACME-1",`, `{"body":"See these",
		"reply_block":{"node":"comment/00000000-0000-4000-8000-000000010021","text":"an earlier build's quote"},
		"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"],
		"references_changed_truncated_projects":{"issue":{"PRIV":101}}}`))
	reader := only("ACME")
	reader.LeavesUnknownQuote = true
	shown, err := Read(data).Cut(reader)
	if err != nil || bytes.Contains(shown, []byte("PRIV")) || bytes.Contains(shown, []byte("references_changed_truncated")) {
		t.Errorf("a message with cut kinds is shown as %s, %v, want none of them", shown, err)
	}
	if !bytes.Contains(shown, []byte("an earlier build's quote")) {
		t.Errorf("the quote that Dispatch judges is gone from %s", shown)
	}
	if shown, err := Read(data).Cut(only("ACME")); err != nil || bytes.Contains(shown, []byte("an earlier build's quote")) {
		t.Errorf("a reader whose quote nobody judges gets %s, %v, want none", shown, err)
	}
}
