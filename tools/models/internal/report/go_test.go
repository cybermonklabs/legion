package report

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestPassingGoLogStaysInReportNotConsole(t *testing.T) {
	for _, tc := range []struct {
		stage, status string
		printed       bool
	}{{"go-tests", verdict.Pass, false}, {"fuzz", verdict.Pass, false}, {"go-tests", verdict.Fail, true}, {"go-tests", verdict.NoResult, true}, {"simulate", verdict.Pass, true}} {
		r := fixture()
		row := result("good", tc.stage, tc.status, nil)
		row.Verdict.Trace = "replayed 104 traces\n"
		var stdout bytes.Buffer
		r.Record(&stdout, row)
		if strings.Contains(stdout.String(), "replayed 104 traces") != tc.printed {
			t.Errorf("%s %s console: %s", tc.stage, tc.status, &stdout)
		}
		found := false
		for _, e := range eventsFor(r) {
			if strings.Contains(e.Output, "replayed 104 traces") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s %s discarded report evidence", tc.stage, tc.status)
		}
	}
}

func TestQuietGoLogDoesNotHideFollowingFailureEvidence(t *testing.T) {
	r := fixture()
	row := result("good", "go-tests", verdict.Pass, nil)
	row.Verdict.Trace = "same useful evidence\n"
	var stdout bytes.Buffer
	r.Record(&stdout, row)
	row.Verdict.Status = verdict.Fail
	r.Record(&stdout, row)
	if !strings.Contains(stdout.String(), "same useful evidence") {
		t.Fatal("failure evidence suppressed after a quiet passing check")
	}
}
