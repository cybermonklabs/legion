package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestMergeTopics(t *testing.T) {
	t.Parallel()
	item := Interest{Topics: []string{"notifications.github.>", "notifications.slack.*.*.mention"}}
	next := Merge(item, []string{"notifications.slack.*.*.mention", "notifications.agent.s1"})
	want := []string{"notifications.github.>", "notifications.slack.*.*.mention", "notifications.agent.s1"}
	if !slices.Equal(next.Topics, want) {
		t.Fatalf("Merge topics = %q, want %q", next.Topics, want)
	}
}

func TestRemoveTopics(t *testing.T) {
	t.Parallel()
	item := Interest{Topics: []string{"a", "b", "c"}}
	next := Remove(item, []string{"b"})
	if len(next.Topics) != 2 {
		t.Fatalf("expected 2 topics, got %d", len(next.Topics))
	}
	if next.Topics[0] != "a" || next.Topics[1] != "c" {
		t.Fatalf("unexpected topics: %#v", next.Topics)
	}
	clear := Remove(item, nil)
	if len(clear.Topics) != 0 {
		t.Fatalf("expected full removal, got %#v", clear.Topics)
	}
}

// A stopped interest keeps its public fields. A field from a newer build
// stays in storage but is not returned to a listener client.
func TestAnInterestAnswersEveryKeyTheWireDeclares(t *testing.T) {
	t.Parallel()
	const fixture = `{"session_id":"s1","machine_id":"","dir":"/d","topics":["notifications.team.x"],"updated_at":42,"stopped":true,"future":{"k":1}}`
	item, err := decodeInterestValue([]byte(fixture))
	if err != nil {
		t.Fatalf("decode a newer build's interest: %v", err)
	}
	answer, err := json.Marshal(item.Wire())
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	var got struct {
		listenerwire.Interest
		Future json.RawMessage `json:"future"`
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		t.Fatalf("decode the public interest: %v", err)
	}
	want := listenerwire.Interest{SessionID: "s1", Dir: "/d", Topics: []string{"notifications.team.x"}, UpdatedAt: 42, Stopped: true}
	if !reflect.DeepEqual(got.Interest, want) || got.Future != nil {
		t.Fatalf("public interest = %+v, future = %s; want %+v without future", got.Interest, got.Future, want)
	}
	rewritten, err := encodeInterest(item)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	var before, after map[string]any
	if err := json.Unmarshal([]byte(fixture), &before); err != nil {
		t.Fatalf("decode the expected record: %v", err)
	}
	if err := json.Unmarshal(rewritten, &after); err != nil {
		t.Fatalf("decode the rewritten record: %v", err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("rewritten record = %v, want %v", after, before)
	}
}
