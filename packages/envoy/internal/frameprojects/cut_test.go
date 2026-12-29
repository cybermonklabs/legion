package frameprojects

import (
	"bytes"
	"errors"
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
