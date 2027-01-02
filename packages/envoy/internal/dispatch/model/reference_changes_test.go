package model

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAskCarriesTheBacklinkCountKey(t *testing.T) {
	count := 3
	encoded, err := json.Marshal(Ask{ID: "ask-1", ReferencedByCount: &count})
	if err != nil {
		t.Fatalf("encode ask: %v", err)
	}
	ask := map[string]any{}
	if err := json.Unmarshal(encoded, &ask); err != nil {
		t.Fatalf("decode ask: %v", err)
	}
	if ask[ReferencedByCountKey] != float64(count) {
		t.Fatalf("ask[%q] = %#v, want %d: %s", ReferencedByCountKey, ask[ReferencedByCountKey], count, encoded)
	}
}

func TestEachReadersCopyOfAnEventIsCutByWhatThatReaderSees(t *testing.T) {
	t.Parallel()
	issues := func(project string, count int) []ChangedReference {
		targets := make([]ChangedReference, count)
		for index := range targets {
			targets[index] = ChangedReference{Kind: "issue", ID: project + "-" + strconv.Itoa(index+1)}
		}
		return targets
	}
	agentAsks, agentBlocks, document := make([]ChangedReference, 120), make([]ChangedReference, 300), "document"
	for index := range agentAsks {
		agentAsks[index] = ChangedReference{Kind: "ask", ID: "ask-" + strconv.Itoa(index)}
	}
	for index := range agentBlocks {
		agentBlocks[index] = ChangedReference{Kind: "block", ID: "agent/ses/plan#b" + strconv.Itoa(index), ArtifactID: &document}
	}
	copyFor := func(t *testing.T, payload ReferenceChangesPayload, projects []string) []byte {
		t.Helper()
		stored, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(stored, &fields); err != nil {
			t.Fatal(err)
		}
		cut, err := contracts.ProjectableDispatchEvent("comment.created").Apply(stored, fields,
			func(project string) bool { return slices.Contains(projects, project) }, func() bool { return true }, func() bool { return false },
			func(item contracts.DispatchReference) bool {
				return item.Kind == "ask" && len(item.ID)%2 == 0 || item.Kind == "block"
			})
		if err != nil {
			t.Fatal(err)
		}
		if cut == nil {
			cut = stored
		}
		shown, err := contracts.WithoutReferenceProjects(cut)
		if err != nil {
			t.Fatal(err)
		}
		return shown
	}
	for _, row := range []struct {
		name    string
		targets []ChangedReference
		stored  int
	}{
		{"as many as the limit beside one of another project", slices.Concat(issues("PRIV", 1), issues("PUB", 100)), 101},
		{"one more than the limit beside one of another project", slices.Concat(issues("PRIV", 1), issues("PUB", 101)), 102},
		{"few beside many of another project", slices.Concat(issues("PRIV", 400), issues("PUB", 30)), 131},
		{"two projects that pass the limit together", slices.Concat(issues("PUB", 60), issues("PRIV", 60)), 120},
		{"many of each", slices.Concat(issues("PUB", 150), issues("PRIV", 150)), 202},
		{"questions that name no project", slices.Concat(agentAsks, issues("PRIV", 1)), 121},
		{"blocks of one document that names no project", slices.Concat(agentBlocks, issues("PUB", 2)), 103},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			payload := NewReferenceChangesPayload(ReferenceChanges{Targets: row.targets})
			if len(payload.ReferencesChanged) != row.stored || payload.ReferencesChangedTruncated || payload.ReferencesChangedTruncatedKinds != nil {
				t.Errorf("the event is stored with %d targets, want %d and no kind cut", len(payload.ReferencesChanged), row.stored)
			}
			for _, projects := range [][]string{nil, {"PUB"}, {"PRIV"}, {"PUB", "PRIV"}} {
				if got, want := copyFor(t, payload, projects), copyFor(t, ReferenceChangesPayload{ReferencesChanged: row.targets}, projects); !bytes.Equal(got, want) {
					t.Errorf("a reader of %v gets %.300s, want what the whole list gives: %.300s", projects, got, want)
				}
			}
		})
	}
}
