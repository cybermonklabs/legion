//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAnOutageIssueAndItsCommentShareOneCommitTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOutageRig(t)
	delivery := apitest.TickingDelivery()
	api.ServerDepsForTest(rig.Served).Events.TimeDeliveries(delivery)
	if response := rig.Send(t, "one-commit", apitest.OutageJoin(1, 61, "A/x", "launch refused")); response.Code != http.StatusOK {
		t.Fatalf("open the outage issue: %d %s", response.Code, response.Body.String())
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	var issue, comment int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select (select id from events where type = 'issue.created'), (select id from events where type = 'comment.created')
	`).Scan(&issue, &comment); err != nil {
		t.Fatalf("read the outage issue's events: %v", err)
	}
	if times[issue].IsZero() || !times[issue].Equal(times[comment]) {
		t.Errorf("the issue's event %d and the comment's %d of one commit are timed %v, want one time", issue, comment, times)
	}
}
