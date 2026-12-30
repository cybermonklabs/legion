//go:build testhooks

package rest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		setter        core.PutSetterForTest
		caller        string
		unchanged     bool
	}{
		"the setter's equal PUT":                         {equal, current, core.SetByForTest("alice"), "alice", true},
		"another caller's equal PUT":                     {equal, current, core.SetByForTest("alice"), "bob", false},
		"an equal PUT where nobody set it":               {equal, current, core.SetByForTest(""), "alice", false},
		"any caller's equal PUT where no setter is kept": {equal, current, core.NoSetterRecordedForTest, "bob", true},
		"the setter's PUT of another state":              {widgetAnswer{State: "declined", Text: &text, Until: &at}, current, core.SetByForTest("alice"), "alice", false},
		"the setter's PUT of another text":               {widgetAnswer{State: "answered", Text: &other, Until: &at}, current, core.SetByForTest("alice"), "alice", false},
		"the setter's PUT leaving the text out":          {widgetAnswer{State: "answered", Until: &at}, current, core.SetByForTest("alice"), "alice", false},
		"the setter's PUT of another selection":          {widgetAnswer{State: "answered", Selected: []string{"a"}, Text: &text, Until: &at}, current, core.SetByForTest("alice"), "alice", false},
		"the setter's PUT of a later time":               {widgetAnswer{State: "answered", Text: &text, Until: &later}, current, core.SetByForTest("alice"), "alice", false},
		"any caller's PUT that changes a member":         {widgetAnswer{State: "answered", Text: &other, Until: &at}, current, core.NoSetterRecordedForTest, "bob", false},
	} {
		if got := core.PutChangesNothingForTest(test.sent, test.current, test.setter, test.caller); got != test.unchanged {
			t.Errorf("%s: changes nothing = %v, want %v", name, got, test.unchanged)
		}
	}
}
