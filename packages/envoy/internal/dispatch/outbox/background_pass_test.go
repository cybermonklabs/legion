//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestABatchOfThePublisherLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	const second = "T-2"
	rig := newServedRig(t, true)
	first := rig.event(t)
	rig.exec(t, `insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TT', 2, 'Another issue', $2, '{"kind":"user","id":"alice"}', 'V')`, second, "role:"+rig.route)
	other := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(second), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Title: "Another issue"}},
	})
	rig.exec(t, `update events set notify = true where id = $1`, other.ID)
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
	storetest.RequireOneTimeToGiveWay(t, rig.database, store.IssueOwner(relayIssue), store.IssueOwner(second), func(ctx context.Context) error {
		rig.outbox.scan(ctx, unfenced{})
		return nil
	})
	for _, event := range []model.Event{first, other} {
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Errorf("event %d is not recorded as published", event.ID)
		}
	}
	comments := map[string]int{}
	for _, comment := range undeliveredComments(t, rig.database) {
		comments[comment.issue]++
	}
	if fmt.Sprint(comments) != "map[T-1:1 T-2:1]" {
		t.Errorf("the issues were told %v, want each once", comments)
	}
}

func TestAPassOverTheKeptMessagesLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	const endsByNotice, endsByKeep, second = "ends-by-notice", "ends-by-keep", "T-2"
	rig := newRoleRig(t)
	noticed := keptToTheLastNotice(t, rig, holding(t, rig.withIssueMessages(t, rig.deps())), endsByNotice)
	kept := rig.routedEvent(t, second, endsByKeep, model.Actor{Kind: "user", ID: "alice"})
	if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where published_at is null`); err != nil {
		t.Fatal(err)
	}
	owedExpiry(t, rig.database, kept.ID, endsByKeep, 1, 999991, nil)
	refusing := failingKeeps{Client: rig.client, role: endsByKeep, err: envoybustest.ErrRefused}
	outbox := holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing)))
	storetest.RequireOneTimeToGiveWay(t, rig.database, store.IssueOwner("T-1"), store.IssueOwner(second), func(ctx context.Context) error {
		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
			return fmt.Errorf("the pass failed")
		}
		return nil
	})
	for _, event := range []model.Event{noticed, kept} {
		if told := undeliveredCount(t, rig.database, event.ID); told != 1 {
			t.Errorf("event %d has %d undelivered comments, want one", event.ID, told)
		}
	}
}
