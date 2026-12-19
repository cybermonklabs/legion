package githubfake_test

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// captureScript is the script that captures the sample, and publicRepository the one repository
// it times, which is public; ownerAndName is the shape of a repository's name.
const (
	captureScript    = "testdata/capture-github-latency.sh"
	publicRepository = "cybermonklabs/legion"
)

var ownerAndName = regexp.MustCompile(`[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+`)

// The fixture the fake replays is the capture the spec names: 200 timed check-run reads, each
// with the count of check runs its head has, and 50 timed reads of each other sampled endpoint,
// with the date, the class of machine and the command that captured them. The command is the
// capture script beside the file, and the file names no repository but the public one it timed.
func TestTheLatencySampleHoldsTwoHundredCheckRunReadsAndTwoHundredOthers(t *testing.T) {
	t.Parallel()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatalf("DefaultSample: %v", err)
	}
	if sample.CapturedAt.IsZero() || sample.Source == "" {
		t.Errorf("the sample names captured_at %v and source %q; want each recorded", sample.CapturedAt, sample.Source)
	}
	if program, _, _ := strings.Cut(sample.Command, " "); program != captureScript {
		t.Errorf("the sample names the command %q; want %s and its arguments", sample.Command, captureScript)
	} else if _, err := os.Stat(program); err != nil {
		t.Errorf("the sample's command names %s, which is not beside it: %v", program, err)
	}
	if sample.Repository != publicRepository {
		t.Errorf("the sample timed the repository %q; want the public %s", sample.Repository, publicRepository)
	}
	raw, err := os.ReadFile("testdata/github-latency.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range ownerAndName.FindAllString(string(raw), -1) {
		if name != publicRepository && name != captureScript {
			t.Errorf("the sample names %q; want no repository but %s", name, publicRepository)
		}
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
