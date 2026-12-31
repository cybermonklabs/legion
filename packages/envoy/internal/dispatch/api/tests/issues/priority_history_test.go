//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
)

func TestPriorityHistory(t *testing.T) {
	t.Parallel()
	stamps := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.WithNow(clock.Real(), stamps.Now)})
	next := func() time.Time {
		stamps.Advance(time.Second)
		return stamps.Now()
	}
	apitest.CreateTestProject(t, handler, "CORE")
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	bob := model.Actor{Kind: "user", ID: "bob", Proven: true}

	madeAt := next()
	made := apitest.CreateTestPriority(t, handler, map[string]any{
		"id": "ship-the-daemon", "title": "Ship the daemon", "owner": "alice",
	}, "alice")
	next()
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "cut-the-queue", "title": "Cut the queue"}, "bob")

	renamedAt := next()
	renamed := patchTestPriority(t, handler, made.ID, map[string]any{"title": "Ship the daemon everywhere"}, "bob")
	describedAt := next()
	described := patchTestPriority(t, handler, made.ID, map[string]any{
		"description": "# Why\n\nThe daemon runs every workspace.",
	}, "bob")
	ownedAt := next()
	owned := patchTestPriority(t, handler, made.ID, map[string]any{"owner": "bob"}, "alice")
	movedAt := next()
	moved := patchTestPriority(t, handler, made.ID, map[string]any{
		"rank": map[string]any{"after": "cut-the-queue"},
	}, "alice")

	advancedAt := next()
	issue := apitest.CreateAdvancingIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Daemon work", "advances": []string{made.ID},
	}, "alice")
	retractedAt := next()
	retracted := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"advances": []string{}, "advances_revision": apitest.ReadTestIssue(t, handler, issue.Key).AdvancesRevision,
	}, "bob")
	if retracted.Code != http.StatusOK {
		t.Fatalf("retract %s's relation to %s: status=%d body=%s",
			issue.Key, made.ID, retracted.Code, retracted.Body.String())
	}

	acts := readPriorityHistory(t, handler, made.ID)
	want := []displaymodel.PriorityAct{
		{Field: prioritystore.RelationAdvances, Issue: issue.Key, Asserted: false, Actor: bob, At: retractedAt},
		{Field: prioritystore.RelationAdvances, Issue: issue.Key, Asserted: true, Actor: alice, At: advancedAt},
		{Field: prioritystore.AttributeRank, Value: moved.Rank, Asserted: true, Actor: alice, At: movedAt},
		{Field: prioritystore.AttributeOwner, Value: owned.Owner, Asserted: true, Actor: alice, At: ownedAt},
		{Field: prioritystore.AttributeDescription, Value: described.Description, Asserted: true, Actor: bob, At: describedAt},
		{Field: prioritystore.AttributeTitle, Value: renamed.Title, Asserted: true, Actor: bob, At: renamedAt},
		{Field: prioritystore.AttributeTitle, Value: made.Title, Asserted: true, Actor: alice, At: madeAt},
		{Field: prioritystore.AttributeRank, Value: made.Rank, Asserted: true, Actor: alice, At: madeAt},
		{Field: prioritystore.AttributeOwner, Value: "alice", Asserted: true, Actor: alice, At: madeAt},
		{Field: prioritystore.AttributeDescription, Value: "", Asserted: true, Actor: alice, At: madeAt},
		{Field: prioritystore.AttributeState, Value: prioritystore.StateLive, Asserted: true, Actor: alice, At: madeAt},
		{Field: prioritystore.AttributeVisibility, Value: prioritystore.VisibilityProject, Asserted: true, Actor: alice, At: madeAt},
	}
	if len(acts) != len(want) {
		t.Fatalf("the history of %s holds %d acts, want the %d written: %+v", made.ID, len(acts), len(want), acts)
	}
	for index, act := range acts {
		wanted := want[index]
		if act.Field != wanted.Field || act.Value != wanted.Value || act.Issue != wanted.Issue ||
			act.Asserted != wanted.Asserted || act.Actor != wanted.Actor {
			t.Errorf("act %d = %+v, want %+v", index, act, wanted)
		}
		if !act.At.Equal(wanted.At) {
			t.Errorf("act %d (%s, value %q, issue %q) carries the moment %v, want %v, the moment its write was made",
				index, act.Field, act.Value, act.Issue, act.At, wanted.At)
		}
		if index > 0 && act.At.After(acts[index-1].At) {
			t.Errorf("act %d was written at %v, later than the act above it at %v: the history is newest first",
				index, act.At, acts[index-1].At)
		}
	}
	if moved.Rank == made.Rank {
		t.Fatalf("the move left %s where it was (%q), so the history holds one order and not two", made.ID, moved.Rank)
	}

	for _, act := range acts {
		if act.Value == "Cut the queue" {
			t.Errorf("the history of %s holds an act of the other priority: %+v", made.ID, act)
		}
	}

	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities/no-such-priority/history", nil, "alice")
	code, text := testserver.RefusalOf(t, missing)
	if missing.Code != http.StatusNotFound || code != apicode.PriorityNotFound.V1Name() {
		t.Fatalf("the history of an id no priority carries: status=%d code=%s error=%q, want 404 %s",
			missing.Code, code, text, apicode.PriorityNotFound.V1Name())
	}
	if !strings.Contains(text, "no-such-priority") {
		t.Fatalf("the refusal %q does not name the id it was asked for", text)
	}
}

func readPriorityHistory(t *testing.T, handler http.Handler, id string) []displaymodel.PriorityAct {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities/"+id+"/history", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the history of priority %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]displaymodel.PriorityAct](t, response)
}
