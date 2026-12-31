package mergebot

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
)

type refusingBucket struct{ reads int }

func (b *refusingBucket) Read(context.Context, string, int64, int64) (BuildObject, bool, error) {
	b.reads++
	return BuildObject{}, false, errors.New("the bucket refuses every read")
}

// A main failure's link to the failed-targets object comes from the run's recorded rows. A row
// with no recorded link gives it from the object's generation in that row, and the bucket is not
// read again.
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
		{name: "object_generation", evidence: BuildEvent{Kind: BuildEvidence, Job: "p1", Objects: []BuildObjectRef{failed}},
			want: "https://console.cloud.google.com/storage/browser/_details/runs/merge-bot/p1/failed-targets.json;generation=7"},
		{name: "no_object", evidence: BuildEvent{Kind: BuildEvidence, Job: "p1"}, err: "location is unknown for Job p1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bucket := &refusingBucket{}
			tester := &BuildTester{Bucket: bucket, Settings: BuildSettings{Bucket: "runs", Prefix: "merge-bot/"}}
			events := []BuildEvent{
				tc.evidence,
				{Kind: BuildResult, Result: "failed", FailedParts: []BuildFailedPart{{Job: "p1",
					File: &FailedTargetsFile{Targets: []FailedTarget{{Label: target, Status: "FAILED"}}}}}},
				{Kind: BuildEvidence, Cause: &Cause{Complete: true, Targets: []CauseTarget{{Label: target, Status: "FAILED"}}}},
			}
			links, err := mainFailureEvidence(tester, events, true)
			if bucket.reads != 0 {
				t.Fatalf("the bucket was read %d times; the recorded rows give the link", bucket.reads)
			}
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
