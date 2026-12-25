package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskMutationWakesDependentIssues(t *testing.T) {
	tour := newRouteTour(t)
	project, foreign := tour.project(t), tour.project(t)
	parent := createAtCutIssue(t, tour.handler, project, "Parent waiting for its child", nil)
	child := createAtCutIssue(t, tour.handler, project, "Child with work", map[string]any{"parent": parent})
	direct := createAtCutIssue(t, tour.handler, foreign, "Issue blocked by the child and parent", map[string]any{
		"blocked_by": []string{child, parent},
	})
	throughParent := createAtCutIssue(t, tour.handler, project, "Issue blocked only by the parent", map[string]any{
		"blocked_by": []string{parent},
	})
	unrelated := createAtCutIssue(t, tour.handler, project, "Issue with no dependency", nil)
	unrelatedTopic := contracts.DispatchIssueSubject(project, unrelated, "issue.created")
	rig := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: child}, daemon: outageByItsDaemon(t, tour, project, nil).As}
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "consumer", "role": "implementer", "needs": []string{"work"}})
	snapshot := rig.snapshot(t)
	consumerWaiting := false
	for _, task := range snapshot.Tasks {
		if task.ID == "consumer" {
			consumerWaiting = !task.Ready
		}
	}
	if !consumerWaiting {
		t.Fatalf("the authored consumer should wait for work, got %+v", snapshot.Tasks)
	}

	const dependentChange = "workflow.task.dependency_changed"
	waitingIssues := map[string]string{
		contracts.DispatchIssueSubject(project, parent, dependentChange):        parent,
		contracts.DispatchIssueSubject(foreign, direct, dependentChange):        direct,
		contracts.DispatchIssueSubject(project, throughParent, dependentChange): throughParent,
	}
	publisher := &recordingOutboxPublisher{}
	runOutboxBeside(t, tour.served.deps, publisher)
	waitForPublished := func(id int64) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("publication of Dispatch event %d", id), func() (bool, bool) {
			var published bool
			if err := tour.database.Pool.QueryRow(t.Context(), "select published_at is not null from events where id = $1", id).Scan(&published); err != nil {
				t.Fatalf("read publication of event %d: %v", id, err)
			}
			return published, published
		})
	}
	var unrelatedCreated int64
	if err := tour.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.created'`, unrelated).Scan(&unrelatedCreated); err != nil {
		t.Fatal(err)
	}
	waitForPublished(unrelatedCreated)
	if _, seen := publisher.quietOf(t, unrelatedCreated)[unrelatedTopic]; !seen {
		t.Fatalf("the outbox never showed the unrelated issue's own creation on %s", unrelatedTopic)
	}

	assertChange := func(after int64, kind string) {
		t.Helper()
		var ids []int64
		if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}')
			from events where issue_key = $1 and type = $2 and id > $3`, child, kind, after).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 1 {
			t.Fatalf("%s committed %d source events after %d, want one: %v", kind, len(ids), after, ids)
		}
		waitForPublished(ids[0])
		eventID := fmt.Sprintf("dispatch-%d", ids[0])
		publisher.mu.Lock()
		items := slices.Clone(publisher.items)
		publisher.mu.Unlock()
		wants := []string{contracts.LegacyDispatchIssueSubject(child, kind), contracts.DispatchIssueSubject(project, child, kind)}
		for topic := range waitingIssues {
			wants = append(wants, topic)
		}
		var seen []string
		keys := make(map[string]string)
		for _, item := range items {
			if item.EventID != eventID {
				continue
			}
			seen = append(seen, item.Topic)
			if target, waiting := waitingIssues[item.Topic]; waiting {
				var wake struct {
					ID       int64  `json:"id"`
					IssueKey string `json:"issue_key"`
					Seq      int64  `json:"seq"`
					Type     string `json:"type"`
				}
				if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
					t.Fatal(err)
				}
				if wake.ID != ids[0] || wake.IssueKey != target || wake.Type != dependentChange || wake.Seq != 0 || item.SourceSession != "" {
					t.Errorf("the wake for %s did not carry just its target and source event identity: %+v", target, item)
				}
				if other, duplicate := keys[item.DedupeKey]; duplicate {
					t.Errorf("%s and %s share dedupe key %q", other, item.Topic, item.DedupeKey)
				}
				keys[item.DedupeKey] = item.Topic
			}
		}
		slices.Sort(wants)
		slices.Sort(seen)
		if !slices.Equal(seen, wants) {
			t.Errorf("published %s %d to %v, want %v", kind, ids[0], seen, wants)
		}
		receipts := publishedDestinations(t, tour.database, ids[0])
		for _, topic := range seen {
			if !slices.Contains(receipts, topic) {
				t.Errorf("source event %d has no publication receipt for %s", ids[0], topic)
			}
		}
	}

	team := uuid.NewString()
	after := eventHead(t, tour.database)
	attempt := rig.take(t, "work", team)
	assertChange(after, report.TaskChangedEvent)

	after = eventHead(t, tour.database)
	wantStatus(t, "reject a close for the wrong attempt", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": uuid.NewString()}), http.StatusConflict)
	var changed bool
	if err := tour.database.Pool.QueryRow(t.Context(), `select exists(select 1 from events where issue_key = $1 and type = $2 and id > $3)`,
		child, report.TaskChangedEvent, after).Scan(&changed); err != nil || changed {
		t.Fatalf("wrong attempt unexpectedly produced a task change: %t, %v", changed, err)
	}

	wantStatus(t, "close the held task", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK)
	assertChange(after, report.TaskChangedEvent)

	const finalized = "pull_request.finalized"
	after = eventHead(t, tour.database)
	var finalization model.Event
	if err := pgx.BeginFunc(t.Context(), tour.database.Pool, func(tx pgx.Tx) error {
		var err error
		finalization, err = tour.served.deps.Events.Append(t.Context(), tx, issueOwner(child).event(
			finalized, model.Actor{Kind: "system", ID: "delivery"},
			map[string]any{
				"repository": "acme/widgets", "number": 7, "base": "main", "state": "merged", "protected": true,
				"head": taskWorkflowHead, "merge": "fedcba9876543210fedcba9876543210fedcba98",
			},
		))
		return err
	}); err != nil {
		t.Fatalf("commit the attributed pull request's finalization event: %v", err)
	}
	tour.served.publish(t.Context(), finalization)
	assertChange(after, finalized)

	after = eventHead(t, tour.database)
	asOfWrite(t, tour.handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "done"}, "alice")
	assertChange(after, "issue.closed")
}
