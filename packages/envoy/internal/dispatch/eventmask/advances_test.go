package eventmask

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAdvancesMaskKeepsOwnAndReachedEntries(t *testing.T) {
	t.Parallel()
	read, err := ReadIssues("issue.updated", []byte(`{"ancestors":["PUBA-6","PRIV-1"],"advances":[{"id":"own-goal","inherited":false},{"id":"record-goal","inherited":true},{"id":"visible-goal","inherited":true,"extra":"keep"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, shared := range []bool{false, true} {
		hidden := Hidden{Issues: map[string]bool{"PRIV-1": true}, AdvancesAt: map[int64][]string{42: {"visible-goal"}}}
		payload, changed, drop, err := read.Mask("issue.updated", 42, hidden, shared)
		if err != nil || !changed || drop {
			t.Fatalf("mask: changed %t, drop %t, error %v", changed, drop, err)
		}
		var got struct {
			Advances []model.IssueAdvance `json:"advances"`
			Withheld []string             `json:"withheld"`
		}
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatal(err)
		}
		want := []model.IssueAdvance{{ID: "own-goal"}, {ID: "visible-goal", Inherited: true}}
		if !slices.Equal(got.Advances, want) {
			t.Errorf("advances = %v, want %v", got.Advances, want)
		}
		if slices.Contains(got.Withheld, "advances") != shared {
			t.Errorf("withheld = %v, want advances marker %t", got.Withheld, shared)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(fields["advances"], &entries); err != nil {
			t.Fatal(err)
		}
		if string(entries[1]["extra"]) != `"keep"` {
			t.Errorf("a kept entry lost its unknown field: %s", payload)
		}
	}
}

func TestAdvancesMaskRequiresAWalkOnlyForHiddenInheritedSources(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		payload string
		hidden  Hidden
		need    bool
	}{
		{`{"ancestors":["PRIV-1"],"advances":[]}`, Hidden{Issues: map[string]bool{"PRIV-1": true}}, false},
		{`{"ancestors":["PRIV-1"],"advances":[{"id":"own","inherited":false}]}`, Hidden{Issues: map[string]bool{"PRIV-1": true}}, false},
		{`{"ancestors":["PRIV-1"],"advances":[{"id":"goal","inherited":true}]}`, Hidden{}, false},
		{`{"ancestors":["PRIV-1"],"advances":[{"id":"goal","inherited":true}]}`, Hidden{Priorities: true, Issues: map[string]bool{"PRIV-1": true}}, false},
		{`{"ancestors":["PRIV-1"],"advances":[{"id":"goal","inherited":true}]}`, Hidden{Issues: map[string]bool{"PRIV-1": true}}, true},
	} {
		read, err := ReadIssues("issue.updated", []byte(row.payload))
		if err != nil {
			t.Fatal(err)
		}
		if got := read.NeedsAdvancesWalk(row.hidden); got != row.need {
			t.Errorf("needs walk = %t, want %t: %s", got, row.need, row.payload)
		}
		if _, _, _, err := read.Mask("issue.updated", 42, row.hidden, false); (err != nil) != row.need {
			t.Errorf("mask error = %v, want missing-walk error %t", err, row.need)
		}
	}
}
