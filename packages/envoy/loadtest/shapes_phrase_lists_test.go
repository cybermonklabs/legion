package main

import (
	"strings"
	"testing"
	"time"
)

func TestShapesReportNamesRunsOfOneCopyWithDifferentPhrases(t *testing.T) {
	t.Parallel()
	in, _ := testCampaignSchedule(t)
	run := func(list string, samples int) testRun {
		r := shared("prod-32", 4000, passingLines())
		r.files = map[string]any{summaryFileName: summary{Mix: &mixRecord{Schedule: testReplay(in, 0, time.Hour),
			Search: &searchRecord{Quotes: &searchQuotesRecord{Reading: &searchPhraseReading{ListSHA256: list, Samples: samples, Planned: 10}}}}}}
		return r
	}
	for list, differ := range map[string]bool{"same": false, "other": true} {
		sum, err := runShapesReportOn(t, run("same", 10), run(list, 4))
		if err != nil {
			t.Fatal(err)
		}
		if said := strings.Contains(renderShapesMarkdown(sum), "4 of 10 samples weighed, and 10 of 10"); said != differ {
			t.Errorf("the report names two runs of one copy with the lists same and %s: %t, want %t", list, said, differ)
		}
	}
}
