package mergebot

import (
	"maps"
	"strings"
	"testing"
)

// A main failure's link to the failed-targets object is the link that the part's evidence row
// recorded. A row that recorded none gives no link, also where it names the object's generation:
// every evidence row records the link where the part stored that object.
func TestMainFailureLinkComesFromTheRecordedRows(t *testing.T) {
	t.Parallel()
	const target = "//pkg/x:x_test"
	const recorded = "https://console.cloud.google.com/storage/browser/_details/runs/merge-bot/p1/failed-targets.json;generation=3"
	failed := BuildObjectRef{Name: BuildFailedObject, Generation: 7, Size: 40, SHA256: "ab"}
	for _, tc := range []struct {
		name     string
		evidence BuildEvent
		want     string
		err      string
	}{
		{name: "recorded_link", evidence: BuildEvent{Kind: BuildEvidence, Job: "p1", Objects: []BuildObjectRef{failed}, FailedTargetsURL: recorded}, want: recorded},
		{name: "object_without_link", evidence: BuildEvent{Kind: BuildEvidence, Job: "p1", Objects: []BuildObjectRef{failed}}, err: "location is unknown for Job p1"},
		{name: "no_object", evidence: BuildEvent{Kind: BuildEvidence, Job: "p1"}, err: "location is unknown for Job p1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := []BuildEvent{
				tc.evidence,
				{Kind: BuildResult, Result: "failed", FailedParts: []BuildFailedPart{{Job: "p1",
					File: &FailedTargetsFile{Targets: []FailedTarget{{Label: target, Status: "FAILED"}}}}}},
				{Kind: BuildEvidence, Cause: &Cause{Complete: true, Targets: []CauseTarget{{Label: target, Status: "FAILED"}}}},
			}
			links, err := mainFailureEvidence(events, true)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("links = %v, err = %v; want an error with %q", links, err, tc.err)
				}
				return
			}
			if want := map[string]string{target: tc.want}; err != nil || !maps.Equal(links, want) {
				t.Fatalf("links = %v, err = %v; want %v", links, err, want)
			}
		})
	}
}
