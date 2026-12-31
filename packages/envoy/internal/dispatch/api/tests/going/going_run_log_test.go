//go:build testhooks

package going_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheBarsOwnReadsAreLoggedAsThePersonTheyAreMadeFor(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	ctx, w := t.Context(), testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Logger: logger})
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	run := w.Claimed(t, w.Bob, "when does the pelican sail")
	before := len(apitest.AccessLines(t, logged))
	for _, path := range []string{"/api/v2/issues/FERRY-1", "/api/v2/search-results?q=pelican", "/api/v2/issues/FERRY-999"} {
		if _, err := run.Get(ctx, "Read", path); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
	}
	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 3 {
		t.Fatalf("three reads of the bar write %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		apitest.Carries(t, line, "caller_kind=user", "caller="+apitest.CommandWitnessBob)
		if strings.Contains(line, "pelican") {
			t.Errorf("the access-log line holds a word of the question: %s", line)
		}
	}
	api.ServerDetachedForTest(w.Server).Wait()
	record := testserver.OneSearchRecord(t, w.Db, "words = $1", "pelican")
	if got, err := json.Marshal([]any{record.Source, record.CallerKind, record.CallerID}); err != nil || string(got) != `["answerer","user","`+apitest.CommandWitnessBob+`"]` {
		t.Errorf("the search of the bar is recorded as %s (%v), want the answerer's for bob", got, err)
	}
}

func TestAChangesFirstPlanLogsOneBarPlanRecord(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Logger: logger, BuildCommit: "3482759d"})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Dock timetable")
	id, _ := w.ParkProposal(t, "Rename the dock timetable", apitest.E4Rename(t, issue, "Published timetable"))
	got := apitest.AwaitRunRecord(t, logged, id)
	if got["aid"] != "bar-plan" || got["outcome"] != "waiting" || got["build"] != "3482759d" {
		t.Fatalf("the run's record is %v, want one bar-plan record, waiting, on build 3482759d", got)
	}
	if records := apitest.RunRecords(t, logged, "bar-plan"); len(records) != 1 {
		t.Fatalf("the run logged %d bar-plan records, want 1: %v", len(records), records)
	}
}
