package githubfake_test

import (
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The fixture the fake replays is the capture the spec names: 200 timed check-run reads, each
// with the count of check runs its head has, and 50 timed reads of each other sampled endpoint,
// with the date, the class of machine and the command that captured them.
func TestTheLatencySampleHoldsTwoHundredCheckRunReadsAndTwoHundredOthers(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatalf("DefaultSample: %v", err)
	}
	if sample.CapturedAt.IsZero() || sample.Source == "" || sample.Command == "" {
		t.Errorf("the sample names captured_at %v, source %q and command %q; want each recorded", sample.CapturedAt, sample.Source, sample.Command)
	}
	reads := map[string]int{}
	for i, read := range sample.Reads {
		reads[read.Endpoint]++
		if read.Status == 0 || read.TimeStartTransfer <= 0 || read.TimeTotal < read.TimeStartTransfer || read.Bytes <= 0 {
			t.Errorf("read %d (%s) has status %d, time_starttransfer %v, time_total %v and %d bytes; want each measured",
				i, read.Endpoint, read.Status, read.TimeStartTransfer, read.TimeTotal, read.Bytes)
		}
		if (read.CheckRuns != nil) != (read.Endpoint == "check_runs") {
			t.Errorf("read %d (%s) has a check-run count %v; want one on each check-runs read and on no other", i, read.Endpoint, read.CheckRuns)
		}
	}
	want := map[string]int{"check_runs": 200, "commit_pulls": 50, "repository": 50, "compare": 50, "pull_request": 50}
	if len(reads) != len(want) {
		t.Errorf("the sample holds reads of %v; want %v", reads, want)
	}
	for endpoint, count := range want {
		if reads[endpoint] != count {
			t.Errorf("the sample holds %d reads of %s; want %d", reads[endpoint], endpoint, count)
		}
	}
}
