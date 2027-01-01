//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestARecordedResultIsTimedFromItsCommitWhileGitHubIsAsked(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, "acme/widgets")
	issue := testserver.IssueInRepository(t, handler, "RESB", "acme/widgets", "Timed from its commit")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := clocktest.New(committed)
	delivery := events.NewLiveDelivery(metrics.New(), clock)
	api.ServerDepsForTest(served).Events.TimeDeliveries(delivery)
	fake.Answers(func(string, string) string {
		clock.Advance(7 * time.Second)
		return "[]"
	})
	if recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if !clock.Now().After(committed) {
		t.Fatal("GitHub was not asked, so nothing here is tested")
	}
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select id from events where type = 'result.recorded'`).Scan(&id); err != nil {
		t.Fatalf("read the result's event: %v", err)
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	if got := times[id]; !got.Equal(committed) {
		t.Errorf("the result's event is timed at %v, want its commit at %v", got, committed)
	}
}
