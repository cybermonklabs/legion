package unchangedput

import (
	"testing"
	"time"
)

type widgetAnswer struct {
	State    string     `json:"state"`
	Selected []string   `json:"selected"`
	Text     *string    `json:"text"`
	Until    *time.Time `json:"until"`
	internal string
}

func TestAnEqualPutBySetterChangesNothing(t *testing.T) {
	t.Parallel()
	text, other := "Yes.", "No."
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	sameInstant := at.In(time.FixedZone("UTC+1", 3600))
	later := at.Add(time.Second)
	current := widgetAnswer{State: "answered", Selected: nil, Text: &text, Until: &at, internal: "the row's"}
	equal := widgetAnswer{State: "answered", Selected: []string{}, Text: new(string), Until: &sameInstant, internal: "the body's"}
	*equal.Text = text

	for name, test := range map[string]struct {
		sent, current widgetAnswer
		setter        Setter
		caller        string
		unchanged     bool
	}{
		"the setter's equal PUT":                         {equal, current, SetBy("alice"), "alice", true},
		"another caller's equal PUT":                     {equal, current, SetBy("alice"), "bob", false},
		"an equal PUT where nobody set it":               {equal, current, SetBy(""), "alice", false},
		"any caller's equal PUT where no setter is kept": {equal, current, NoSetterRecorded, "bob", true},
		"the setter's PUT of another state":              {widgetAnswer{State: "declined", Text: &text, Until: &at}, current, SetBy("alice"), "alice", false},
		"the setter's PUT of another text":               {widgetAnswer{State: "answered", Text: &other, Until: &at}, current, SetBy("alice"), "alice", false},
		"the setter's PUT leaving the text out":          {widgetAnswer{State: "answered", Until: &at}, current, SetBy("alice"), "alice", false},
		"the setter's PUT of another selection":          {widgetAnswer{State: "answered", Selected: []string{"a"}, Text: &text, Until: &at}, current, SetBy("alice"), "alice", false},
		"the setter's PUT of a later time":               {widgetAnswer{State: "answered", Text: &text, Until: &later}, current, SetBy("alice"), "alice", false},
		"any caller's PUT that changes a member":         {widgetAnswer{State: "answered", Text: &other, Until: &at}, current, NoSetterRecorded, "bob", false},
	} {
		if got := ChangesNothing(test.sent, test.current, test.setter, test.caller); got != test.unchanged {
			t.Errorf("%s: changes nothing = %v, want %v", name, got, test.unchanged)
		}
	}
}
