package session

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

func TestTheFactsOfALossAreReadAsTheyWereRecorded(t *testing.T) {
	t.Parallel()
	refused := visible.Refusal("unread")
	for name, facts := range map[string]struct {
		recorded ExpiryAccessFacts
		want     visible.RecordedFacts
	}{
		"an event": {
			ExpiryAccessFacts{Projects: []string{"ONE", "TWO"}, Login: "login:ONE,FIVE", Referenced: []string{"THREE"}, ReferencesUnread: "unread", OriginFamily: "dispatch", Asks: &ExpiryAsks{Unplaced: true, Quote: true, Results: []string{"FOUR"}, ResultsUnread: "unread", Undelivered: []string{""}}},
			visible.RecordedFacts{OriginFamily: "dispatch", Projects: []string{"ONE", "TWO"}, Login: "login:ONE,FIVE", MentionedProjects: []string{"THREE"}, MentionErr: refused, Unplaced: true, Quote: true, Results: []string{"FOUR"}, ResultErr: refused, Undelivered: []string{""}},
		},
		"a private name": {
			ExpiryAccessFacts{PrivateRecord: true, Projects: []string{"HIDDEN", "ONE"}, Asks: &ExpiryAsks{}},
			visible.RecordedFacts{Private: &visible.PrivateName{Project: "HIDDEN"}, Projects: []string{"ONE"}},
		},
		"a private name that nobody can read": {
			ExpiryAccessFacts{PrivateRecord: true, Unread: "unread", Asks: &ExpiryAsks{}},
			visible.RecordedFacts{Private: &visible.PrivateName{Err: refused}, ProjectErr: refused},
		},
		"facts from before a message's questions were recorded": {
			ExpiryAccessFacts{Projects: []string{"ONE"}},
			visible.RecordedFacts{Projects: []string{"ONE"}, Results: []string{""}},
		},
	} {
		raw, err := json.Marshal(facts.recorded)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ReadRecordedFacts(raw); err != nil || !reflect.DeepEqual(got, facts.want) {
			t.Errorf("%s: %s reads as %+v, %v; want %+v", name, raw, got, err, facts.want)
		}
	}
}

func TestAFactThatNoBuildKnewYetCannotBeJudged(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"projects":["ONE"],"a_later_fact":true}`, `{"asks":{"a_later_question":true}}`, `{"projects":"ONE"}`} {
		if facts, err := ReadRecordedFacts(json.RawMessage(raw)); !errors.Is(err, ErrUnknownFact) {
			t.Errorf("%s reads as %+v, %v; want %v", raw, facts, err, ErrUnknownFact)
		}
	}
}
