package frameprojects

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/roleframe"
)

func only(project string) func(string) bool {
	return func(asked string) bool { return asked == project }
}

func TestACutLeavesTheTextForTheNextReader(t *testing.T) {
	t.Parallel()
	event := issueEvent("issue.updated", `"issue_key":"ACME-1",`, `{"blocked_by":["PRIV-2","ACME-3"]}`)
	data := stored(t, lane, "dispatch", event)
	twice := append(bytes.TrimSuffix(bytes.Clone(data), []byte("}")), `,"x":1,"X":2}`...)

	failing := Read(twice)
	for try := range 2 {
		if shown, err := failing.Cut(only("ACME"), nil); !errors.Is(err, roleframe.ErrAmbiguousKey) || shown != nil {
			t.Errorf("try %d of a cut that fails: %s, %v, want no text and an ambiguous key", try+1, shown, err)
		}
	}

	text := Read(data)
	for try := range 2 {
		shown, err := text.Cut(only("ACME"), nil)
		if err != nil || bytes.Contains(shown, []byte("PRIV-2")) || !bytes.Contains(shown, []byte("ACME-3")) {
			t.Errorf("cut %d for a reader without PRIV: %s, %v", try+1, shown, err)
		}
	}
	if shown, err := text.Cut(func(string) bool { return true }, nil); err != nil || !bytes.Equal(shown, data) {
		t.Errorf("a reader of every project gets %s, %v, want the text itself", shown, err)
	}
	quoted := stored(t, lane, "agent", event)
	if shown, err := Read(quoted).Cut(only("ACME"), nil); err != nil || !bytes.Equal(shown, quoted) {
		t.Errorf("an agent's message that quotes an event is shown as %s, %v, want the text itself", shown, err)
	}
	if shown, err := Read(stored(t, lane, "dispatch", "no event")).Cut(only("ACME"), nil); !errors.Is(err, ErrDispatchProjectUnread) || shown != nil {
		t.Errorf("a Dispatch message of no known project is shown as %s, %v, want an error", shown, err)
	}
}

func TestACutShowsWhatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const (
		issue    = `"issue_key":"ACME-1",`
		reply    = `"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":"PRIV-2 waits","quote":"PRIV-2 waits"}`
		repaired = `"author":{"kind":"system","id":"parent-status-rule"},"body":"Dispatch's parent status rule (R24): PRIV-2 is done"`
		delivery = `"delivery":{"attempt":1,"mode":"steer","comment_id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","target":"session:ses_v"}`
	)
	updated := func(owner, payload string) []byte {
		return stored(t, lane, "dispatch", issueEvent("comment.updated", owner, "{"+payload+"}"))
	}
	beside := func(field string, data []byte) []byte {
		return bytes.Replace(data, []byte(`"source":`), []byte(field+`,"source":`), 1)
	}
	for _, row := range []struct {
		name             string
		data             []byte
		seesUnknownReply func() bool
		part, summary    string
		err              error
	}{
		{"a source that stands twice", beside(`"source":"agent"`, updated(issue, reply)), nil, "", "", roleframe.ErrAmbiguousKey},
		{"a doubled key in the event's payload", updated(issue, `"body":"look","Body":"PRIV-2 waits"`), nil, "", "", roleframe.ErrAmbiguousKey},
		{"a quoted reply that cannot be read", updated(issue, `"reply_block":"PRIV-2 waits"`), nil, "", "", ErrDispatchProjectUnread},
		{"a quoted reply of an unknown project", updated(issue, reply), nil,
			`"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":""}`, "", nil},
		{"a quoted reply of an unknown project, for a reader who may see it", updated(issue, reply), func() bool { return true }, reply, "", nil},
		{"the summary of an issue's comment", beside(`"payload_summary":"ACME-1 comment updated: PRIV-2 is done"`, updated(issue, repaired)), nil,
			`"body":"Dispatch changed this issue because of an issue."`, "ACME-1 comment updated: Dispatch changed this issue because of an issue.", nil},
		{"the summary of a document's comment", beside(`"payload_summary":"ACME/spec comment updated: PRIV-2 is done"`, updated(`"issue_key":null,"project":"ACME",`, `"artifact_slug":"spec",`+repaired)), nil,
			`"body":"Dispatch changed this issue because of an issue."`, "ACME/spec comment updated: Dispatch changed this issue because of an issue.", nil},
		{"the delivery beside a cut event", stored(t, lane, "dispatch", `{"event":`+issueEvent("comment.created", issue,
			`{"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"ACME-1","artifact_id":null,"artifact_name":"","reply_to":null,"ask_id":null,"author":{"kind":"user","id":"alice"},`+
				`"body":"look","created_at":"2026-11-23T20:00:00Z","mentions":[],"deliveries":[],`+reply+`}`)+`,`+delivery+`}`), nil,
			`,` + delivery + `}`, "", nil},
	} {
		shown, err := Read(row.data).Cut(only("ACME"), row.seesUnknownReply)
		var got struct {
			Payload string `json:"payload"`
			Summary string `json:"payload_summary"`
		}
		if shown != nil && json.Unmarshal(shown, &got) != nil {
			t.Errorf("%s: %s is no message", row.name, shown)
		}
		if (shown == nil) != (row.err != nil) || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
			t.Errorf("%s: %s, %v, want %v", row.name, shown, err, row.err)
		}
		if !strings.Contains(got.Payload, row.part) || got.Summary != row.summary || bytes.Contains(shown, []byte("PRIV-2")) != strings.Contains(row.part, "PRIV-2") {
			t.Errorf("%s: %s, want %s in the payload and the summary %q", row.name, shown, row.part, row.summary)
		}
	}
}

func TestAPlanCutKeepsMemberOrderOfVisibleNeeds(t *testing.T) {
	t.Parallel()
	const visibleNeed = `{"issue":"ACME-2","reference":"dispatch://ACME-2"}`
	const hiddenNeed = `{"reference":"dispatch://PRIV-3","issue":"PRIV-3"}`
	const visibleInput = `{"revision":"visible","issue":"ACME-2"}`
	const hiddenInput = `{"issue":"PRIV-3","revision":"hidden"}`
	const visibleRef = `"dispatch:\/\/ACME-2"`
	const lists = `"needs":[` + visibleRef + `],"qualified_needs":[` + visibleNeed + `],"dependency_inputs":[` + visibleInput + `]`
	const untouched = `{"id":"untouched","child_issue":"ACME-2",` + lists + `}`
	const mixed = `{"id":"mixed","needs":["dispatch://PRIV-3",` + visibleRef + `],"qualified_needs":[` + hiddenNeed + `,` + visibleNeed +
		`],"dependency_inputs":[` + hiddenInput + `,` + visibleInput + `]}`
	event := issueEvent("plan.recorded", `"project":"ACME","issue_key":"ACME-1",`, `{"tasks":[`+mixed+`,`+untouched+`]}`)
	data := stored(t, lane, "dispatch", event)
	shown, err := Read(data).Cut(only("ACME"), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tasks":[{"id":"mixed",` + lists + `},` + untouched + `]}`
	if got := Read(shown).Event["payload"]; string(got) != want {
		t.Fatalf("the frame payload is %s, want %s", got, want)
	}
	if all, err := Read(data).Cut(func(string) bool { return true }, nil); err != nil || !bytes.Equal(all, data) {
		t.Fatalf("a reader of every project gets %s, %v, want the original frame", all, err)
	}
}
