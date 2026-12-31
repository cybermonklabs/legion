//go:build testhooks

package issues_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheGoWriterAndTheTriggerTogetherWriteTwoCopies(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Settle: time.Hour, ControllerFeedWrites: true})
	since := newestEventID(t, rig.Database)
	issue := rig.Issue(t, apitest.BrokerTestProject, "One create and two writers", nil)
	source := sourceEventID(t, rig.Database, issue.Key, "issue.created")
	feeds := feedsSince(t, rig.Database, since)
	copies := feeds[apitest.BrokerTestProject]
	for _, feed := range copies {
		t.Logf("copy %d to BRK: write %s %d by %+v, changes %+v, text %q", feed.id, feed.payload.Write.EventType, feed.payload.Write.EventID,
			feed.payload.Write.Actor, feed.payload.Changes, feed.payload.Text)
	}
	if len(feeds) != 1 || len(copies) != 2 {
		t.Fatalf("feeds %+v, want two copies to BRK alone", feeds)
	}
	for _, feed := range copies {
		if feed.payload.Write.EventType != "issue.created" || feed.payload.Write.EventID != source || !slices.Equal(feedIssues(feed, "created"), []string{issue.Key}) {
			t.Fatalf("copy %d = %+v, want the creation of %s by event %d", feed.id, feed.payload, issue.Key, source)
		}
	}
	t.Logf("DUPLICATE CONTROL: one issue.created event %d of %s gave BRK %d controller.feed copies", source, issue.Key, len(copies))
}
