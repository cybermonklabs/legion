package legion

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestTheReportOfIssuesHoldsNoTitleAndNoTypedText reads the state that the daemon's own tests write and takes the three fields in
// which Dispatch records other issues. Each string there is an issue's key, an id, a time or one word of the daemon's, but for the
// sentence on a missing rank, which the API withholds from a reader who does not see every project. The reason that a person typed
// for the limit of P0 issues stands in the same admission block, and Dispatch records none of it.
func TestTheReportOfIssuesHoldsNoTitleAndNoTypedText(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(daemonAPIFixture("state.json"))
	if err != nil {
		t.Fatalf("read the daemon's state golden: %v", err)
	}
	var bound struct {
		Live struct {
			Reason string `json:"reason"`
		} `json:"live"`
	}
	if err := json.Unmarshal(goldenAdmission(t, body)["p0Bound"], &bound); err != nil || !strings.Contains(bound.Live.Reason, " ") {
		t.Fatalf("the golden's limit of P0 issues has the reason %q (%v), so nobody typed a text next to these fields", bound.Live.Reason, err)
	}
	state, _, err := New(stateServer(t, string(body)).URL).State(t.Context())
	if err != nil {
		t.Fatalf("decode the daemon's own state document: %v", err)
	}

	coded := regexp.MustCompile(`^([A-Z][A-Z0-9]*-[0-9]+|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z|[a-z]+(_[a-z]+)*)$`)
	read := map[string]int{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for name, member := range value {
				walk(path+"."+name, member)
			}
		case []any:
			for _, entry := range value {
				walk(path+"[]", entry)
			}
		case string:
			read[path]++
			if path != FieldAdmission+".rank.unread.reason" && !coded.MatchString(value) {
				t.Errorf("%s holds the text %q, want a key, an id, a time or one word", path, value)
			}
		}
	}
	for _, observation := range state.Observations() {
		if !slices.Contains([]string{FieldAdmission, FieldTree, FieldWaitingOn}, observation.Field) {
			continue
		}
		if strings.Contains(string(observation.Value), bound.Live.Reason) {
			t.Errorf("%s records what a person typed: %s", observation.Field, observation.Value)
		}
		var value any
		if err := json.Unmarshal(observation.Value, &value); err != nil {
			t.Fatal(err)
		}
		walk(observation.Field, value)
	}
	for _, path := range []string{"admission.active[]", "admission.waiting[]", "admission.trees[]", "admission.blocked[].issue", "admission.blocked[].blockedBy[]",
		"admission.held[].issue", "admission.held[].reason", "tree", "waiting_on.kind", "waiting_on.ask"} {
		if read[path] == 0 {
			t.Errorf("the golden has no %s, so this test did not read it: %v", path, slices.Sorted(maps.Keys(read)))
		}
	}
}
