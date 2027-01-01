//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// A task plan the plan holder's current architect selects through its own proven session, not
// through a daemon, is a plan.recorded no issue owns, and it goes out on the record family alone.
// The plan issue's own daemon follows issue subjects only, so the outbox sends the plan's own issue
// exactly one workflow.task.dependency_changed, which carries the record's event id. The same write
// sent again records nothing and wakes the issue no more.
func TestArchitectSelectedTaskPlanWakesItsOwnIssueOnce(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(source.Issue.Key)
	testserver.SetDefaultRepository(t, source.Handler, project, "acme/source")
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source's plan task",
		source.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if workflow.PlanCustody == nil {
		t.Fatalf("missing the source's plan task: %+v", workflow)
	}
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the holding team takes the source's plan task",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, apitest.OutsideTaskTakeBody(
			holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("plan grant %+v does not identify the holding team", grant)
	}
	client := testserver.RunTaskDependencyOutbox(t, source.RouteTour)
	architect := holder.Worker(t, "session-architect")
	planID := uuid.NewString()
	selection := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
		{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work"),
	}}

	before := apitest.EventHead(t, source.Database)
	apitest.WantStatus(t, "the holding team's architect selects the source's plan through its own session",
		source.Call(t, http.MethodPut, "/plans/"+planID, architect, selection), http.StatusOK)
	recorded := planEventAfter(t, source.RouteTour, source.Issue.Key, before)
	for _, row := range apitest.PlanEventsOf(t, source.Database, source.Issue.Key) {
		if row.ID == recorded && (row.IssueKey != nil || row.Seq != 0 || row.Notify || row.Record.ID != planID ||
			row.Actor.Kind != "session" || row.Actor.ID != architect.Token) {
			t.Fatalf("plan event %d is %+v, want plan %s by session %s, owned by no issue, at seq 0, notifying nobody",
				recorded, row, planID, architect.Token)
		}
	}
	testserver.AssertTaskDependencyReceipts(t, source.RouteTour, client.JS(), recorded, map[string]string{source.Issue.Key: project})

	apitest.WantStatus(t, "replay the architect's selection",
		source.Call(t, http.MethodPut, "/plans/"+planID, architect, selection), http.StatusOK)
	if again := planEventAfter(t, source.RouteTour, source.Issue.Key, before); again != recorded {
		t.Fatalf("replaying the selection recorded plan event %d, want only %d", again, recorded)
	}
	if woke := ownIssueWakesAfter(t, source.RouteTour, client, project, source.Issue.Key, before); !slices.Equal(woke, []int64{recorded}) {
		t.Fatalf("the events after %d woke %s through source events %v, want plan event %d alone, once",
			before, source.Issue.Key, woke, recorded)
	}
}

// ownIssueWakesAfter answers the source event ids of the workflow.task.dependency_changed wakes
// that the notification stream holds for issue, from the events committed after the event id
// after. It reads the stream only once every event after after that is about issue - one the issue
// owns, or a record no issue owns that names it - is published: only such an event can wake the
// issue itself.
func ownIssueWakesAfter(t *testing.T, tour *testserver.RouteTour, client *envoybustest.Client, project, issue string, after int64) []int64 {
	t.Helper()
	var committed []int64
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(id order by id), '{}') from events
		where id > $1 and (issue_key = $2 or (issue_key is null and payload->>'issue' = $2))
	`, after, issue).Scan(&committed); err != nil {
		t.Fatalf("read the events about %s after %d: %v", issue, after, err)
	}
	testwait.Until(t, fmt.Sprintf("publication of the %d events after %d", len(committed), after), func() (int, bool) {
		var unpublished int
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select count(*) from event_delivery where id = any($1::bigint[]) and published_at is null
		`, committed).Scan(&unpublished); err != nil {
			t.Fatalf("read publication of the events after %d: %v", after, err)
		}
		return unpublished, unpublished == 0
	})
	js := client.JS()
	stream, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs == 0 {
		t.Fatal("the notification stream stored no messages")
	}
	subject := contracts.DispatchIssueSubject(project, issue, report.TaskDependencyChangedEvent)
	var woke []int64
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatalf("read notification stream message %d: %v", seq, err)
		}
		if message.Subject != subject {
			continue
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode notification stream message %d: %v", seq, err)
		}
		id, err := strconv.ParseInt(item.SourceEventID, 10, 64)
		if err != nil {
			t.Fatalf("the wake on %s names source event %q: %v", subject, item.SourceEventID, err)
		}
		if id > after {
			woke = append(woke, id)
		}
	}
	return woke
}
