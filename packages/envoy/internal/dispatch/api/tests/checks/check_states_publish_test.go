//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestAStateEventIsPublishedForEachCheckAtEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	if events := testserver.SettleOwed(t, rig); len(events) != 0 {
		t.Fatalf("with no open head, the settler published %v, want nothing", apitest.EventLines(events))
	}
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
	wantEventSet(t, "the two heads appear", testserver.SettleOwed(t, rig),
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"},
		apitest.StateWant{Check: "k1", Head: eachHeadH3, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: eachHeadH3, State: "no", Reason: "no_result"})

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	apitest.WantEvents(t, "the tester's fail of k1 at H1", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
}

func TestAStoredStateNamesWhereItsResultsWereRecordedOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	const other = "VAULT"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.RequireTaken(t, "create the other project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": other, "name": other}, "alice"), http.StatusCreated)
	child := apitest.CreatedIssue(t, "file an issue in it", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": other, "title": "Reviews the change", "parent": rig.Issue, "force": true}, "alice")).Key
	record := func(number int, head string) map[string]contracts.DispatchCheckResultSource {
		t.Helper()
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, number, head, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		return map[string]contracts.DispatchCheckResultSource{
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", head): {Project: apitest.CiJobProject, Role: "tester"},
			testserver.EachHeadResult(t, rig.Handler, child, "k1", "reviewer", "pass", head):   {Project: other, Role: "reviewer"},
		}
	}
	settle := func(head string, recorded map[string]contracts.DispatchCheckResultSource) map[string]contracts.DispatchCheckResultSource {
		t.Helper()
		settled := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k1", head)
		if len(settled) != 1 || settled[0].State() != model.PassStandsYes || len(settled[0].Payload.Results) != len(recorded) {
			t.Fatalf("the passes of k1 at %s settle as %v, want one yes by both", head, apitest.EventLines(settled))
		}
		payload := settled[0].Payload
		if len(payload.ResultSources) == 0 {
			return nil
		}
		if len(payload.ResultSources) != len(payload.Results) {
			t.Fatalf("the stored state names the sources %+v of the results %v, want one of each", payload.ResultSources, payload.Results)
		}
		named := map[string]contracts.DispatchCheckResultSource{}
		for index, id := range payload.Results {
			named[id] = payload.ResultSources[index]
		}
		return named
	}
	if named := settle(apitest.EachHeadH1, record(70, apitest.EachHeadH1)); named != nil {
		t.Errorf("with every project public the stored state names the sources %+v, want none", named)
	}
	recorded := record(71, eachHeadH3)
	testserver.MakeProjectPrivate(t, rig.Database, *api.ServerDepsForTest(rig.Served), other)
	if named := settle(eachHeadH3, recorded); !maps.Equal(named, recorded) {
		t.Errorf("with a private project the stored state names the sources %+v, want %+v", named, recorded)
	}
	for _, path := range []string{"/api/v1/issues/" + rig.Issue + "/events", "/api/v2/issues/" + rig.Issue + "/events"} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, "read "+path, response, http.StatusOK)
		if body := response.Body.String(); !strings.Contains(body, model.CheckStateChangedEventType) || strings.Contains(body, contracts.CheckResultSourcesField) {
			t.Errorf("%s lacks the states, or tells where a result was recorded: %s", path, body)
		}
	}
}

func TestAPushShowsAFollowerNoCheckThatHoldsNoResult(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The server keeps the rule "+check+" names.") + "\n")
	}
	rig := testserver.NewCheckStatesRig(t, verification.String())
	pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
	testserver.SettleOwed(t, rig)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the implementer's pass of k1 at H1", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
	pushed := testserver.SettleOwed(t, rig)
	reset := make([]apitest.StateWant, 0, len(checks))
	for _, check := range checks {
		reset = append(reset, apitest.StateWant{Check: check, Head: eachHeadH2, State: "no", Reason: "no_result"})
	}
	wantEventSet(t, "the push to H2", pushed, reset...)
	if shown := shownToFollowers(t, pushed); len(shown) != 0 {
		t.Fatalf("the push to H2 shows a follower of %s %d of its %d events, want none: %v", rig.Issue, len(shown), len(pushed), apitest.EventLines(shown))
	}

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH2)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", eachHeadH2)
	tested := testserver.SettleOwed(t, rig)
	wantEventSet(t, "the tester's pass of k1 and fail of k2 at H2", tested,
		apitest.StateWant{Check: "k1", Head: eachHeadH2, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: eachHeadH2, State: "no", Reason: "fail"})
	if shown := shownToFollowers(t, tested); len(shown) != len(tested) {
		t.Fatalf("the tester's results at H2 show a follower %d of their %d events, want each: %v", len(shown), len(tested), apitest.EventLines(shown))
	}
}

func TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 72, eachHeadH4, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	testserver.SettleOwed(t, rig)

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server records a result against a check, named by its block id.")+"\n"+
		apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary, "The server answers a read of one check."))
	versioned := testserver.SettleOwed(t, rig)
	wantEventSet(t, "the version that adds k3, removes k2 and moves k1's words", versioned,
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"},
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k3", Head: eachHeadH4, State: "no", Reason: "no_result"})
	added := slices.DeleteFunc(slices.Clone(versioned), func(event apitest.CheckStatesEvent) bool { return event.Check() != "k3" })
	for _, event := range added {
		if !slices.Equal(event.Payload.Checks, []string{"k1", "k3"}) {
			t.Fatalf("the event %s names the checks %v, want [k1 k3]", event.Line(), event.Payload.Checks)
		}
	}
	wantQuiet(t, "k3 added at the three heads", added, true, true, true)
	wantQuiet(t, "the implementer's pass of k1 at H1 taken back", apitest.EventsOfCheck(versioned, "k1", apitest.EachHeadH1), false)

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k3", "tester", "pass", eachHeadH3)
	tested := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "the tester's pass of k3 at H3", tested, apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "yes", Reason: ""})
	wantQuiet(t, "the tester's pass of k3 at H3", tested, false)
}

func TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady(t *testing.T) {
	t.Parallel()
	threeChecks := apitest.CheckStatesTwoChecks + "\n" + apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary, "The server answers a read of one check.")
	rig := testserver.NewCheckStatesRig(t, threeChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 72, eachHeadH4, "open", rig.Issue)
	for _, result := range []struct{ check, verdict, head string }{
		{"k1", "pass", apitest.EachHeadH1}, {"k2", "pass", apitest.EachHeadH1}, {"k3", "fail", apitest.EachHeadH1},
		{"k1", "pass", eachHeadH3}, {"k3", "fail", eachHeadH3},
		{"k1", "pass", eachHeadH4}, {"k2", "pass", eachHeadH4}, {"k3", "pass", eachHeadH4},
	} {
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, result.check, "tester", result.verdict, result.head)
	}
	testserver.SettleOwed(t, rig)

	rig.Upload(t, rig.Issue, apitest.CheckStatesTwoChecks)
	removed := testserver.SettleOwed(t, rig)
	wantEventSet(t, "the version that removes k3", removed,
		apitest.StateWant{Check: "", Head: apitest.EachHeadH1, State: "", Reason: ""}, apitest.StateWant{Check: "", Head: eachHeadH3, State: "", Reason: ""}, apitest.StateWant{Check: "", Head: eachHeadH4, State: "", Reason: ""})
	for _, event := range removed {
		if !slices.Equal(event.Payload.Checks, []string{"k1", "k2"}) {
			t.Fatalf("the set form %s names the checks %v, want [k1 k2]", event.Line(), event.Payload.Checks)
		}
	}
	if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, eachHeadH3, "k3"); held {
		t.Fatal("the state of k3 at H3, which the document no longer holds, is still published")
	}
	wantQuiet(t, "H1, which the removal made ready", apitest.EventsOfCheck(removed, "", apitest.EachHeadH1), false)
	wantQuiet(t, "H3, where k2 still holds no result", apitest.EventsOfCheck(removed, "", eachHeadH3), true)
	wantQuiet(t, "H4, ready before the version as after it", apitest.EventsOfCheck(removed, "", eachHeadH4), true)

	t.Run("removal wakes followers while an already published CI pass is unread", func(t *testing.T) {
		t.Parallel()
		remaining := apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The tester verifies the result.") + "\n" +
			apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server.")
		rig := testserver.NewCheckStatesRig(t, remaining+"\n"+apitest.CheckStatesBlock("k2", apitest.CiCheckOrdinary, "The tester verifies the logs."))
		for _, head := range []struct {
			sha, conclusion string
			pr, run         int
		}{{apitest.EachHeadH1, "success", 70, 901}, {eachHeadH3, "failure", 71, 902}} {
			rig.Ci.Webhook(apitest.CiJobRepository, head.sha, apitest.CheckStatesJob, int64(head.run), "completed", head.conclusion, apitest.CiRunCompletedAt)
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, head.pr, head.sha, "open", rig.Issue)
			storedResult(t, rig, "k1", "tester", "pass", head.sha, "")
			storedResult(t, rig, "k2", "tester", "fail", head.sha, "")
		}
		before := testserver.SettleOwed(t, rig)
		wantCISuccess(t, "CI passed at H1 before the outage", apitest.EventsOfCheck(before, "k3", apitest.EachHeadH1), apitest.EachHeadH1)
		apitest.WantEvents(t, "CI failed at H3 before the outage", apitest.EventsOfCheck(before, "k3", eachHeadH3),
			apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "no", Reason: "fail"})

		(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		rig.Upload(t, rig.Issue, remaining)
		removed := testserver.SettleOwed(t, rig)
		wantEventSet(t, "the version that removes k2 during the failure", removed,
			apitest.StateWant{Check: "", Head: apitest.EachHeadH1, State: "", Reason: ""}, apitest.StateWant{Check: "", Head: eachHeadH3, State: "", Reason: ""})
		wantQuiet(t, "the removal can make H1 ready", apitest.EventsOfCheck(removed, "", apitest.EachHeadH1), false)
		wantQuiet(t, "the removal leaves a published failure at H3", apitest.EventsOfCheck(removed, "", eachHeadH3), true)
	})
}

func TestAVersionThatSwapsACheckShowsAFollowerAHeadItMadeReady(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH3, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH3)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "pass", eachHeadH3)
	testserver.SettleOwed(t, rig)

	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server records a result against a check.")+"\n"+
		apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server at the head."))
	swapped := testserver.SettleOwed(t, rig)
	wantEventSet(t, "the version that replaces k2 with k3", swapped,
		apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k3", Head: eachHeadH3, State: "yes", Reason: ""})
	wantQuiet(t, "k3 at H1, which the version made ready", apitest.EventsOfCheck(swapped, "k3", apitest.EachHeadH1), false)
	wantQuiet(t, "k3 at H3, ready before the version as after it", apitest.EventsOfCheck(swapped, "k3", eachHeadH3), true)
}

func TestAHeadWithNoRepositoryConsumesNoCheckStateSerial(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	ctx := store.WithSystemWork(t.Context())
	good := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Repo: apitest.CiJobRepository, Head: apitest.EachHeadH1, PullRequests: []int{70}, Checks: []string{}})
	bad := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Head: eachHeadH3, PullRequests: []int{71}, Checks: []string{}})
	after := apitest.LastEventID(t, rig.Database)
	if _, err := api.CheckStatesSettlerPublishForTest(rig.Settler, ctx, rig.Issue, nil, 0, *api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{Heads: []api.HeadStatesForTest{good, bad}})); err == nil {
		t.Fatal("a head without a repository was published, want the settle refused")
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Fatalf("the refused settle left %v in the log, want the event of the head before the one with no repository rolled back", apitest.EventLines(events))
	}
	if holdsPublishedSet(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1) {
		t.Fatal("the refused settle stored the set of the head before the one with no repository, want it rolled back")
	}
	if serial, err := api.CheckStatesSerialForTest(ctx, rig.Database.Pool, rig.Issue); err != nil || serial != 0 {
		t.Fatalf("serial after the refused settle = %d, %v; want 0", serial, err)
	}
	settled, err := api.CheckStatesSettlerPublishForTest(rig.Settler, ctx, rig.Issue, nil, 0, *api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{Heads: []api.HeadStatesForTest{good}}))
	if err != nil {
		t.Fatalf("publish the corrected settle: %v", err)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); api.CheckStatesSettledEventsForTest(&settled) != 1 || len(events) != 1 {
		t.Fatalf("the corrected settle says that it published %d events and left %v in the log, want one check state event", api.CheckStatesSettledEventsForTest(&settled), apitest.EventLines(events))
	}
	if !holdsPublishedSet(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1) {
		t.Fatal("the corrected settle stored no set at H1")
	}
	if serial, err := api.CheckStatesSerialForTest(ctx, rig.Database.Pool, rig.Issue); err != nil || serial != 1 {
		t.Fatalf("serial after the corrected settle = %d, %v; want 1", serial, err)
	}
}

func TestAChangeOfStatePublishesOneCheckStateChangedEvent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.HoldRole(t, rig.Handler, rig.Issue, "tester", "ses-tester")
	testserver.SettleOwed(t, rig)
	after := apitest.LastEventID(t, rig.Database)

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	testserver.SettleOwed(t, rig)
	var types []string
	rows, err := rig.Database.Pool.Query(context.Background(),
		`select type from events where issue_key = $1 and id > $2 and type <> 'result.recorded' order by id`, rig.Issue, after)
	if err != nil {
		t.Fatalf("read the new events of %s: %v", rig.Issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventType string
		if err := rows.Scan(&eventType); err != nil {
			t.Fatalf("read an event type: %v", err)
		}
		types = append(types, eventType)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the new events: %v", err)
	}
	rows.Close()
	if !slices.Equal(types, []string{model.CheckStateChangedEventType}) {
		t.Fatalf("the pass of k1 at H1 appended %v on %s beside its result.recorded, want exactly one %s", types, rig.Issue, model.CheckStateChangedEventType)
	}
	events := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the tester's pass of k1 at H1", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if events[0].Issue != rig.Issue || events[0].Actor != model.CheckStatesActor {
		t.Fatalf("the event is on %s by %+v, want on %s by %+v", events[0].Issue, events[0].Actor, rig.Issue, model.CheckStatesActor)
	}
}

func TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	testserver.SettleOwed(t, rig)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	fail := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
	version := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1").Version

	events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k1", apitest.EachHeadH1)
	if len(events) != 1 {
		t.Fatalf("the settle published %d events of k1 at H1, want one", len(events))
	}
	got := events[0].Payload
	artifact, check, state := rig.Verification, "k1", "no"
	want := model.CheckStateChangedEventPayload{
		Issue: rig.Issue, CheckArtifactID: &artifact, Repo: apitest.CiJobRepository, Head: apitest.EachHeadH1,
		PullRequests: []int{70}, Checks: []string{"k1", "k2"}, Check: &check, CheckVersion: &version,
		State: &state, Reason: "fail", Roles: []string{}, Results: []string{fail}, CICase: "", Serial: 1,
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("the payload of k1 at H1 is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	parseWithContractsSchema(t, events[0].Raw)
}

var publishContractsBun = sync.OnceValue(func() error {
	install := os.Getenv("LEGION_LAZY_BUN_CHECKOUT_INSTALL")
	publisher := os.Getenv("LEGION_LAZY_BUN_CHECKOUT_TOOL")
	if install == "" && publisher == "" &&
		(os.Getenv("TEST_SRCDIR") == "" || os.Getenv("TEST_WORKSPACE") == "" || os.Getenv("TEST_TARGET") == "") {
		return nil
	}
	root := os.Getenv("LEGION_TEST_CHECKOUT")
	if install == "" || publisher == "" || root == "" {
		return fmt.Errorf("the contract parser needs the declared Bun install, publisher, and source tree")
	}
	output, err := exec.CommandContext(context.Background(), "bash", publisher, "publish", install, root).CombinedOutput()
	if err != nil {
		return fmt.Errorf("publish the declared Bun install: %w\n%s", err, output)
	}
	log.Printf("state-event Bun checkout: %s", strings.TrimSpace(string(output)))
	return nil
})

func parseWithContractsSchema(t *testing.T, payloads ...[]byte) {
	t.Helper()
	if err := publishContractsBun(); err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun is not on PATH, and the stored payload must be parsed with @legion/contracts' schema: %v", err)
	}
	encoded, err := json.Marshal(func() []json.RawMessage {
		raw := make([]json.RawMessage, len(payloads))
		for index, payload := range payloads {
			raw[index] = payload
		}
		return raw
	}())
	if err != nil {
		t.Fatalf("encode the payloads: %v", err)
	}
	file := filepath.Join(t.TempDir(), "payloads.json")
	if err := os.WriteFile(file, encoded, 0o600); err != nil {
		t.Fatalf("write the payloads: %v", err)
	}
	contracts := testcheckout.In(t, filepath.Join("../../..", "..", "..", "..", "contracts"))
	cmd := exec.CommandContext(t.Context(), bun, "-e", `import { CheckStateChangedEventPayloadSchema } from "./src/index.ts";
const payloads = JSON.parse(await Bun.file(process.env.CHECK_STATE_PAYLOADS).text());
for (const payload of payloads) CheckStateChangedEventPayloadSchema.parse(payload);
console.log("parsed " + payloads.length);`)
	cmd.Dir = contracts
	cmd.Env = append(os.Environ(), "CHECK_STATE_PAYLOADS="+file)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "parsed ") {
		t.Fatalf("CheckStateChangedEventPayloadSchema refuses a stored payload of %s: %v\n%s", encoded, err, out)
	}
}

// TestEachKindOfChangePublishesTheNewState: each kind of write that can change a state publishes
// it, each in a rig of its own: a result recorded, a result retracted, the words of a check moved
// by a document version, a head moved by delivery.UpsertPullRequestHead, a CI run concluded in
// Dispatch's CI record, success or cancelled, by a batch of the CI lane, which marks the issue
// itself (check_states_owe_commit), two runs of the check's job in one attempt of one suite that
// concluded apart, a check CI proves added after its run ended success, failure or cancelled, and a
// new head whose CI run already ended success. An ordinary check added
// is TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult's, and a check removed, which
// publishes the head's new set of checks in the set form, is
// TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady's. It fails at a settler that
// appends no check.state_changed. A state of no result that replaces a fail or a pass, that
// follows a CI run that ended cancelled, or that reads two runs of the check's job in one attempt
// of one suite ambiguous after its run went on, is not quiet: those cases fail at an events.Quiet
// that reads every state of no result quiet, or every one whose CI case is not ended, and the
// added check whose run ended cancelled also at a settler that marks quiet the state of no result
// of every check that held no state at the head, without asking whether its run ended. The added
// check whose run ended failure is shown too, and the yes of the new head's first state: they fail
// at a settler that marks quiet every state of a check that held no state at the head. The yes of
// the added check whose run ended success is quiet, since a check added alone makes no head ready:
// it fails at a settler that shows it. The first state of a CI run at a new head is quiet: it fails
// at a settler that shows it.
func TestEachKindOfChangePublishesTheNewState(t *testing.T) {
	t.Parallel()
	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		testserver.SettleOwed(t, rig)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
		apitest.WantEvents(t, "a recorded fail", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	})
	t.Run("retracted", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		fail := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", apitest.EachHeadH1)
		testserver.SettleOwed(t, rig)
		if retracted := apitest.RetractAsPerson(t, rig.Handler, fail, "The run was against the wrong build."); retracted.Code != http.StatusCreated {
			t.Fatalf("retract the fail: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "the fail retracted", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		wantQuiet(t, "the fail retracted", events, false)
	})
	t.Run("words moved through a document version", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH3)
		testserver.SettleOwed(t, rig)
		before := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1").Version
		rig.Upload(t, rig.Issue, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server records a result against a check, named by its block id.")+"\n"+
			apitest.CheckStatesBlock("k2", apitest.CiCheckOrdinary, "The server answers a read of the results."))
		version := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), "k1").Version
		if version == before {
			t.Fatalf("the new words left k1 at version %d", version)
		}
		events := testserver.SettleOwed(t, rig)
		wantEventSet(t, "k1's words moved", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k1", Head: eachHeadH3, State: "no", Reason: "no_result"})
		for _, event := range events {
			if event.Payload.CheckVersion == nil || *event.Payload.CheckVersion != version {
				t.Fatalf("the event %s names version %v of k1, want %d", event.Line(), event.Payload.CheckVersion, version)
			}
		}
		wantQuiet(t, "k1's words moved", events, false, false)
	})
	t.Run("head moved through delivery.UpsertPullRequestHead", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, "", apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(0))
		testserver.SettleOwed(t, rig)
		pushHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, eachHeadH2, rig.Issue, apitest.FormerSecond(10))
		wantEventSet(t, "a push that moves #70 to H2", testserver.SettleOwed(t, rig),
			apitest.StateWant{Check: "k1", Head: eachHeadH2, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: eachHeadH2, State: "no", Reason: "no_result"})
		if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); !held {
			t.Fatal("the state of k1 at H1, a former head of #70, which is still open, is no longer published")
		}
	})
	for _, ended := range []struct {
		conclusion, state, reason string
		roles                     []string
	}{
		{"success", "yes", "", []string{core.CiResultRoleForTest}},
		{"cancelled", "no", "no_result", []string{}},
	} {
		t.Run("CI concluded "+ended.conclusion+" through check_states_owe_commit", func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			started := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
			if len(started) != 1 || started[0].State() != "no" || started[0].Payload.CICase != core.CiCaseNotCompletedForTest {
				t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", apitest.EventLines(started), core.CiCaseNotCompletedForTest)
			}
			wantQuiet(t, "k3 at H1 while its run goes on", started, true)
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", ended.conclusion, apitest.CiRunCompletedAt)
			events := testserver.SettleOwed(t, rig)
			apitest.WantEvents(t, "k3's run concluded", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: ended.state, Reason: ended.reason})
			if !slices.Equal(events[0].Payload.Roles, ended.roles) || events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("k3 at H1 once its run concluded: roles %v, ci_case %q, want %v and %s", events[0].Payload.Roles, events[0].Payload.CICase, ended.roles, ended.conclusion)
			}
			wantQuiet(t, "k3's run concluded", events, false)
		})
	}
	t.Run("CI concluded ambiguous through check_states_owe_commit", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		const suite, start = 900, "2026-11-12T09:51:00Z"
		rig.Ci.WorkflowRun(apitest.CiJobRepository, apitest.EachHeadH1, suite, apitest.CiWorkflowPath, "pull_request", suite, 1, apitest.CiAttemptStartedAt)
		rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, suite, "in_progress", "", start, "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		started := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
		if len(started) != 1 || started[0].State() != "no" || started[0].Payload.CICase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", apitest.EventLines(started), core.CiCaseNotCompletedForTest)
		}
		wantQuiet(t, "k3 at H1 while its run goes on", started, true)
		rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, suite, "completed", "success", start, "2026-11-12T09:55:00Z")
		rig.Ci.ActionsRun(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, suite, "completed", "failure", start, "2026-11-12T09:56:00Z")
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "k3's two runs concluded apart", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		if events[0].Payload.CICase != "ambiguous" {
			t.Fatalf("k3 at H1 once its two runs concluded apart: ci_case %q, want ambiguous", events[0].Payload.CICase)
		}
		wantQuiet(t, "k3's two runs concluded apart", events, false)
	})
	for _, ended := range []struct {
		conclusion, state, reason string
		quiet                     bool
	}{
		{"success", "yes", "", true},
		{"failure", "no", "fail", false},
		{"cancelled", "no", "no_result", false},
	} {
		t.Run("an added CI check whose run already ended "+ended.conclusion, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", ended.conclusion, apitest.CiRunCompletedAt)
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			testserver.SettleOwed(t, rig)
			rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)
			events := testserver.SettleOwed(t, rig)
			what := "k3 added after its run ended " + ended.conclusion
			apitest.WantEvents(t, what, events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: ended.state, Reason: ended.reason})
			if events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("%s: the event names ci_case %q, want %s", what, events[0].Payload.CICase, ended.conclusion)
			}
			wantQuiet(t, what, events, ended.quiet)
		})
	}
	t.Run("a new head whose CI run already ended success", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
		apitest.WantEvents(t, "k3 at the new head H1", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
		wantQuiet(t, "k3 at the new head H1", events, false)
	})
	t.Run("another CI run passes at the same commit", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server."))
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		for _, id := range []int64{901, 902} {
			rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, id, "completed", "success", apitest.CiRunCompletedAt)
			events := testserver.SettleOwed(t, rig)
			what := fmt.Sprintf("passing CI run %d", id)
			wantCISuccess(t, what, events, apitest.EachHeadH1)
			if results := events[0].Payload.Results; !slices.Equal(results, []string{fmt.Sprintf("ci-run:%d", id)}) {
				t.Fatalf("%s published results %v", what, results)
			}
		}
		rig.Owe(t, rig.Issue)
		apitest.WantEvents(t, "the same passing run read again", testserver.SettleOwed(t, rig))
	})
	t.Run("a published pass while the legacy reader is absent", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server."))
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		before := testserver.SettleOwed(t, rig)
		wantCISuccess(t, "the published pass", before, apitest.EachHeadH1)

		deps := (*api.ServerDepsForTest(rig.Served))
		deps.StagedCI = true
		var eventServing bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select serving from ci_lane_serving`).Scan(&eventServing); err != nil || eventServing {
			t.Fatalf("legacy serving configuration not in effect: serving=%t, err=%v", eventServing, err)
		}
		rig.Settler = rig.SettlerOf(t, deps, "legacy CI without a bus", core.CheckStatesHooksForTest{})
		if (*api.CheckStatesSettlerCiRecordsForTest(rig.Settler)) != nil {
			t.Fatal("the fixture unexpectedly provided a legacy reader")
		}
		rig.Owe(t, rig.Issue)
		apitest.WantEvents(t, "legacy CI read without a reader", testserver.SettleOwed(t, rig))
		wantPublished(t, "legacy CI read without a reader", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1,
			stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
		marks := apitest.MarksHeld(t, rig.Database, rig.Issue)
		if len(marks) != 1 || marks[0].Failures != 1 {
			t.Fatalf("the unread legacy CI record left retry marks %+v, want one first retry", marks)
		}
	})
	t.Run("CI recovery makes a head ready after its ordinary checks passed", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
		rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		evidence := (*api.CheckStatesSettlerEvidenceForTest(rig.Settler))
		(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		storedResult(t, rig, "k1", "tester", "pass", apitest.EachHeadH1, "")
		storedResult(t, rig, "k2", "tester", "pass", apitest.EachHeadH1, "")
		ordinary := testserver.SettleOwed(t, rig)
		wantEventSet(t, "ordinary checks passed", ordinary,
			apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
		marks := apitest.MarksHeld(t, rig.Database, rig.Issue)
		if len(marks) != 1 || marks[0].Failures != 1 {
			t.Fatalf("the failure left %v, want one CI retry mark", marks)
		}
		(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = evidence
		rig.Exec(t, `update check_states_owed set due_at = now() where id = $1`, marks[0].Id)
		recovered := testserver.SettleOwed(t, rig)
		wantCISuccess(t, "CI passed on recovery", recovered, apitest.EachHeadH1)
		wantQuiet(t, "the recovered check made the head ready", recovered, false)
	})
}

func TestEachKindOfCIChangePublishesTheNewStateInLegacyMode(t *testing.T) {
	t.Parallel()
	for _, ended := range []struct {
		conclusion, state, reason string
		roles                     []string
	}{
		{"success", "yes", "", []string{core.CiResultRoleForTest}},
		{"cancelled", "no", "no_result", []string{}},
	} {
		t.Run("CI settled "+ended.conclusion+" through check_states_owe", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
			owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
			rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "in_progress", "", "")
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			started := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
			if len(started) != 1 || started[0].State() != "no" || started[0].Payload.CICase != core.CiCaseNotCompletedForTest {
				t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", apitest.EventLines(started), core.CiCaseNotCompletedForTest)
			}
			wantQuiet(t, "k3 at H1 while its run goes on", started, true)
			rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
			rig.Owe(t, rig.Issue)
			events := testserver.SettleOwed(t, rig)
			apitest.WantEvents(t, "k3's run concluded", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: ended.state, Reason: ended.reason})
			if !slices.Equal(events[0].Payload.Roles, ended.roles) || events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("k3 at H1 once its run concluded: roles %v, ci_case %q, want %v and %s", events[0].Payload.Roles, events[0].Payload.CICase, ended.roles, ended.conclusion)
			}
			wantQuiet(t, "k3's run concluded", events, false)
		})
	}
	t.Run("CI settled ambiguous through check_states_owe", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
		const suite, start = 900, "2026-11-12T09:51:00Z"
		rig.Listener.WorkflowRun(owner, name, 70, apitest.EachHeadH1, suite, apitest.CiWorkflowPath, "pull_request", suite, 1, apitest.CiAttemptStartedAt)
		rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, suite, "in_progress", "", start, "")
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		started := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
		if len(started) != 1 || started[0].State() != "no" || started[0].Payload.CICase != core.CiCaseNotCompletedForTest {
			t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", apitest.EventLines(started), core.CiCaseNotCompletedForTest)
		}
		wantQuiet(t, "k3 at H1 while its run goes on", started, true)
		rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, suite, "completed", "success", start, "2026-11-12T09:55:00Z")
		rig.Listener.ActionsRun(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, suite, "completed", "failure", start, "2026-11-12T09:56:00Z")
		rig.Owe(t, rig.Issue)
		events := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "k3's two runs concluded apart", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
		if events[0].Payload.CICase != "ambiguous" {
			t.Fatalf("k3 at H1 once its two runs concluded apart: ci_case %q, want ambiguous", events[0].Payload.CICase)
		}
		wantQuiet(t, "k3's two runs concluded apart", events, false)
	})
	for _, ended := range []struct {
		conclusion, state, reason string
		quiet                     bool
	}{
		{"success", "yes", "", true},
		{"failure", "no", "fail", false},
		{"cancelled", "no", "no_result", false},
	} {
		t.Run("an added CI check whose run already ended "+ended.conclusion, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, apitest.CheckStatesTwoChecks, apitest.CheckStatesRigOptions{})
			owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
			rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
			testserver.SettleOwed(t, rig)
			rig.Upload(t, rig.Issue, apitest.CheckStatesWithCI)
			events := testserver.SettleOwed(t, rig)
			what := "k3 added after its run ended " + ended.conclusion
			apitest.WantEvents(t, what, events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: ended.state, Reason: ended.reason})
			if events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("%s: the event names ci_case %q, want %s", what, events[0].Payload.CICase, ended.conclusion)
			}
			wantQuiet(t, what, events, ended.quiet)
		})
	}
	t.Run("a new head whose CI run already ended success", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
		rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		events := apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1)
		apitest.WantEvents(t, "k3 at the new head H1", events, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
		wantQuiet(t, "k3 at the new head H1", events, false)
	})
	t.Run("the bus drops and comes back, then a rerun fails", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, apitest.CheckStatesWithCI, apitest.CheckStatesRigOptions{})
		owner, name, _ := strings.Cut(apitest.CiJobRepository, "/")
		pass := stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}
		rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		wantCISuccess(t, "k3 before the drop", apitest.EventsOfCheck(testserver.SettleOwed(t, rig), "k3", apitest.EachHeadH1), apitest.EachHeadH1)

		records := (*api.CheckStatesSettlerCiRecordsForTest(rig.Settler))
		conn := testnats.Connect(t, rig.Listener.Uri)
		(*api.CheckStatesSettlerCiRecordsForTest(rig.Settler)) = rig.Listener.Open(conn)
		conn.Close()
		rig.Owe(t, rig.Issue)
		began := testserver.DatabaseNow(t, rig.Database.Pool)
		apitest.WantEvents(t, "the bus is down", testserver.SettleOwed(t, rig))
		ended := testserver.DatabaseNow(t, rig.Database.Pool)
		wantPublished(t, "the bus is down", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, pass)
		apitest.WantRetryDuring(t, apitest.MarksHeld(t, rig.Database, rig.Issue), began, ended, (*core.CheckStatesScheduleRetryForTest(api.CheckStatesSettlerScheduleForTest(rig.Settler))))

		(*api.CheckStatesSettlerCiRecordsForTest(rig.Settler)) = records
		rig.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.Issue)
		apitest.WantEvents(t, "the bus is back with the same record", testserver.SettleOwed(t, rig))
		wantPublished(t, "the bus is back with the same record", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, pass)
		if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
			t.Fatalf("the completed read left %d marks, want none", left)
		}

		rig.Listener.Webhook(owner, name, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure",
			apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
		rig.Owe(t, rig.Issue)
		failed := testserver.SettleOwed(t, rig)
		apitest.WantEvents(t, "the rerun failed", failed, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
		wantQuiet(t, "the rerun failed", failed, false)
	})
}

func TestAResetOfTheEventLogPublishesNoStateAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	storedResult(t, rig, "k1", "tester", "pass", apitest.EachHeadH1, "")
	storedResult(t, rig, "k2", "tester", "fail", apitest.EachHeadH1, "")
	if before := testserver.SettleOwed(t, rig); len(before) == 0 {
		t.Fatal("the settle before the reset published no event")
	}

	rig.Exec(t, `truncate events restart identity cascade`)
	rig.Owe(t, rig.Issue)
	apitest.WantEvents(t, "the first settle after the reset", testserver.SettleOwed(t, rig))

	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure",
		apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	apitest.WantEvents(t, "a run that fails after the reset", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	rig.Owe(t, rig.Issue)
	apitest.WantEvents(t, "the same failure read again", testserver.SettleOwed(t, rig))
}

func TestOneEventForEachChangeOfAStateOrResultReference(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	writes := []struct {
		check, role, verdict, what string
		want                       []apitest.StateWant
		roles                      []string
	}{
		{"k1", "implementer", "pass", "the implementer's pass of k1", []apitest.StateWant{{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}}, []string{"implementer"}},
		{"k1", "implementer", "pass", "the implementer's second pass of k1", []apitest.StateWant{{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}}, []string{"implementer"}},
		{"k1", "tester", "pass", "the tester's pass of k1", []apitest.StateWant{{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}}, []string{"implementer", "tester"}},
		{"k2", "tester", "fail", "the tester's fail of k2", []apitest.StateWant{{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}}, []string{}},
		{"k2", "tester", "fail", "the tester's second fail of k2", []apitest.StateWant{{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "fail"}}, []string{}},
	}
	var counts []int
	published := make([][]apitest.CheckStatesEvent, len(writes))
	results := make([]string, len(writes))
	var stays apitest.PublishedState
	var staysHeld bool
	var computed api.CheckStateAtForTest
	for i, write := range writes {
		results[i] = testserver.EachHeadResult(t, rig.Handler, rig.Issue, write.check, write.role, write.verdict, apitest.EachHeadH1)
		published[i] = testserver.SettleOwed(t, rig)
		counts = append(counts, len(published[i]))
		if i == 1 {
			stays, staysHeld = apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1")
			computed, _ = computedState(t, rig.Settler, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1")
		}
	}
	if want := []int{1, 1, 1, 1, 1}; !slices.Equal(counts, want) {
		t.Fatalf("the writes published %v events, want %v", counts, want)
	}
	for i, write := range writes {
		apitest.WantEvents(t, write.what, published[i], write.want...)
		for _, event := range published[i] {
			if !api.SameStringSetForTest(event.Payload.Roles, write.roles) {
				t.Fatalf("%s: the event %s names the roles %v, want %v", write.what, event.Line(), event.Payload.Roles, write.roles)
			}
		}
	}
	if first := published[0][0].Payload.Results; !slices.Equal(first, []string{results[0]}) {
		t.Fatalf("the event of the implementer's first pass names the results %v, want that pass, %s", first, results[0])
	}
	for _, i := range []int{1, 4} {
		if refs := published[i][0].Payload.Results; !slices.Equal(refs, []string{results[i]}) {
			t.Fatalf("%s published results %v, want its new result %s", writes[i].what, refs, results[i])
		}
	}
	rig.Owe(t, rig.Issue)
	apitest.WantEvents(t, "settling the same state and result references again", testserver.SettleOwed(t, rig))
	if !staysHeld || stays.State != "yes" || stays.Reason != "" || !api.SameStringSetForTest(stays.Roles, []string{"implementer"}) {
		t.Fatalf("after the implementer's second pass the stored state of k1 at H1 is %s/%s roles %v (held %v), want yes from the implementer",
			stays.State, stays.Reason, stays.Roles, staysHeld)
	}
	if (*api.CheckStateAtStateForTest(&computed)) != "yes" || (*api.CheckStateAtReasonForTest(&computed)) != "" || !api.SameStringSetForTest((*api.CheckStateAtRolesForTest(&computed)), []string{"implementer"}) ||
		!slices.Equal(api.CheckStateAtResultsForTest(&computed), []string{results[1]}) {
		t.Fatalf("after the implementer's second pass Dispatch computes k1 at H1 %s/%s roles %v from the results %v, want yes from the implementer, decided by the second pass, %s",
			(*api.CheckStateAtStateForTest(&computed)), (*api.CheckStateAtReasonForTest(&computed)), (*api.CheckStateAtRolesForTest(&computed)), api.CheckStateAtResultsForTest(&computed), results[1])
	}
}

func TestTheSerialCountsEachStateEventOfTheIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH3, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	testserver.SettleOwed(t, rig)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", eachHeadH3)
	testserver.SettleOwed(t, rig)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	events := apitest.CheckStateEventsAfter(t, rig.Database, 0)
	wantContiguousSerials(t, events, 8)
	if serial, err := api.CheckStatesSerialForTest(t.Context(), rig.Database.Pool, rig.Issue); err != nil || serial != int64(len(events)) {
		t.Fatalf("the check states serial of %s is %d (%v), want %d, the count of the issue's state events", rig.Issue, serial, err, len(events))
	}
}

func wantContiguousSerials(t *testing.T, events []apitest.CheckStatesEvent, least int) {
	t.Helper()
	slices.SortFunc(events, func(a, b apitest.CheckStatesEvent) int { return int(a.Seq - b.Seq) })
	var serials []int64
	for _, event := range events {
		serials = append(serials, event.Payload.Serial)
	}
	if len(serials) < least {
		t.Fatalf("the heads published %d events, want at least %d: %v", len(serials), least, apitest.EventLines(events))
	}
	for index, serial := range serials {
		if serial != int64(index+1) {
			t.Fatalf("the serials in the log's order are %v, want 1 to %d", serials, len(serials))
		}
	}
}

func TestTheSetFormNamesAHeadsChecksAndKeepsTheSerialsContiguous(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	bare := rig.FileIssue(t, "With no Verification document")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 80, eachHeadH4, "open", bare)
	events := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "a head of an issue with no Verification document", events, apitest.StateWant{Check: "", Head: eachHeadH4, State: "", Reason: ""})
	if got := events[0].Payload; got.CheckArtifactID != nil || len(got.Checks) != 0 || got.CheckVersion != nil ||
		!slices.Equal(got.PullRequests, []int{80}) || got.Repo != apitest.CiJobRepository || got.Serial != 1 {
		t.Fatalf("the set form of %s is %s, want no document, no check, #80 at %s, serial 1", bare, events[0].Raw, apitest.CiJobRepository)
	}
	if !strings.Contains(string(events[0].Raw), `"checks": []`) && !strings.Contains(string(events[0].Raw), `"checks":[]`) {
		t.Fatalf("the stored set form %s does not write checks as an empty list", events[0].Raw)
	}
	parsed := []json.RawMessage{events[0].Raw}

	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server records a result against a check."))
	events = testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "k2 removed", events, apitest.StateWant{Check: "", Head: apitest.EachHeadH1, State: "", Reason: ""})
	if got := events[0].Payload; !slices.Equal(got.Checks, []string{"k1"}) || got.CheckArtifactID == nil || *got.CheckArtifactID != rig.Verification {
		t.Fatalf("the set form after k2's removal is %s, want the checks [k1] of %s", events[0].Raw, rig.Verification)
	}
	parsed = append(parsed, events[0].Raw)
	rig.Upload(t, rig.Issue, ":::check{#k1 when=\"after_merge\" "+apitest.CiCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n")
	events = testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "k1 moved to after_merge", events, apitest.StateWant{Check: "", Head: apitest.EachHeadH1, State: "", Reason: ""})
	if got := events[0].Payload; len(got.Checks) != 0 {
		t.Fatalf("the set form of a head with no `before_merge` check is %s, want no check", events[0].Raw)
	}
	if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, "k1"); held {
		t.Fatal("the state of k1, now an after_merge check, is still published")
	}
	parsed = append(parsed, events[0].Raw)
	all := apitest.CheckStateEventsAfter(t, rig.Database, 0)
	var own []apitest.CheckStatesEvent
	for _, event := range all {
		if event.Issue == rig.Issue {
			own = append(own, event)
		}
	}
	wantContiguousSerials(t, own, 4)
	raws := make([][]byte, len(parsed))
	for index, raw := range parsed {
		raws[index] = raw
	}
	parseWithContractsSchema(t, raws...)
}

func TestACheckThatIsNotBeforeMergeHasNoState(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The server records a result against a check.")+"\n"+
		":::check{#k8 when=\"after_merge\" "+apitest.CiCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n\n"+
		":::check{#k9 when=\"default_branch\" "+apitest.CiCheckOrdinary+"}\nThe default branch builds.\n:::\n")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	storedResult(t, rig, "k8", "tester", "pass", apitest.EachHeadH1, "")
	storedResult(t, rig, "k9", "tester", "fail", apitest.EachHeadH1, "")
	events := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "a head with three checks of three kinds", events, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if !slices.Equal(events[0].Payload.Checks, []string{"k1"}) {
		t.Fatalf("the head's set of checks is %v, want [k1]", events[0].Payload.Checks)
	}
	for _, check := range []string{"k8", "k9"} {
		if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); held {
			t.Fatalf("a state of %s, which is no before_merge check, is published", check)
		}
	}
}

func TestAStateNoEventCarriedIsPublishedByTheNextPassWithNoMark(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	appeared := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "H1 appears", appeared, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	wantContiguousSerials(t, appeared, 2)

	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_states set state = 'yes', reason = '' where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held != 0 {
		t.Fatalf("%s holds %d marks before the pass, want none: the pass must find it by its rows", rig.Issue, held)
	}
	after := apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	published := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the pass after H1's rows were stored with no event", published,
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if published[0].Payload.Serial != 3 || published[1].Payload.Serial != 4 {
		t.Fatalf("the serials of the two events are %d and %d, want 3 and 4", published[0].Payload.Serial, published[1].Payload.Serial)
	}
	wantStoredSeqs(t, "after the pass", rig, apitest.EachHeadH1, map[string]int64{"k1": published[0].Seq, "k2": published[1].Seq, "": published[1].Seq})
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held != 0 {
		t.Fatalf("the pass left %d marks of %s, want none", held, rig.Issue)
	}

	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)
	after = apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	set := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the pass after H1's set alone was stored with no event", set, apitest.StateWant{Check: "", Head: apitest.EachHeadH1, State: "", Reason: ""})
	if got := set[0].Payload; got.Serial != 5 || !slices.Equal(got.Checks, []string{"k1", "k2"}) {
		t.Fatalf("the set form is %s, want the checks [k1 k2] and the serial 5", set[0].Raw)
	}
	wantStoredSeqs(t, "after the set form", rig, apitest.EachHeadH1, map[string]int64{"k1": published[0].Seq, "k2": published[1].Seq, "": set[0].Seq})

	after = apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Fatalf("a pass with every row carried by an event published %v, want nothing", apitest.EventLines(events))
	}
}

func TestAPassRepairsLiveDraftCheckStatesAfterTheirMarksWereDrained(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the v1 pass", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	// Leave the project ungated while publishing v2 to get the old build's
	// live-draft rows from a real settle, without writing those rows in the test.
	rig.Upload(t, rig.Issue, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully and prints a receipt."))
	draft := testserver.SettleOwed(t, rig)
	apitest.WantEvents(t, "the live draft invalidated the v1 pass", draft, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	if version := draft[0].Payload.CheckVersion; version == nil || *version != 2 {
		t.Fatalf("the live draft published %s, want check version 2", draft[0].Raw)
	}

	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held == 0 {
		t.Fatal("before emulating the old settler: want a project gate mark to drain")
	}
	rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held != 0 {
		t.Fatalf("before the new settler's pass: %d marks remain, want none", held)
	}
	if seqs := storedSeqs(t, rig, apitest.EachHeadH1); draft[0].Seq <= 0 || seqs[check] != draft[0].Seq || seqs[""] <= 0 {
		t.Fatalf("before the pass: check and set events = %v, want the v2 check event and an already published set", seqs)
	}
	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != "no" || row.Reason != "no_result" {
		t.Fatalf("before the pass: stored state = %+v (found %t), want the live draft's no/no_result", row, held)
	}

	after := apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(rig.Settler, poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())))

	if row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1, check); !held || row.State != "yes" || row.Reason != "" {
		t.Fatalf("after one pass with no marks: stored state = %+v (found %t), want yes for the approved v1, not no/no_result for the live v2", row, held)
	}
	repaired := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the pass restored the approved check at the same head", repaired, apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	if version := repaired[0].Payload.CheckVersion; version == nil || *version != 1 {
		t.Fatalf("the repair published %s, want check version 1", repaired[0].Raw)
	}

	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 2)
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held == 0 {
		t.Fatal("before emulating the old settler: want a review mark to drain")
	}
	rig.Exec(t, `delete from check_states_owed where issue_key = $1`, rig.Issue)
	after = apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(rig.Settler, poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())))
	apitest.WantEvents(t, "the pass found the new approval without an ordinary mark",
		apitest.CheckStateEventsAfter(t, rig.Database, after), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
}

func TestALegacyPublicationWithTheSameApprovalRepairsOnceWithoutWritingSets(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary, "The command exits successfully."))
	apitest.PublishGatedSteps(t, rig.Handler, apitest.CiJobProject, []string{model.GatedStepSpec})
	apitest.ApproveVersion(t, rig.Handler, rig.Verification, "alice", 1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "the approved check", testserver.SettleOwed(t, rig), apitest.StateWant{Check: check, Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	setWrite := func() string {
		t.Helper()
		var xid string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select xmin::text from check_state_sets where issue_key = $1 and head_sha = $2
		`, rig.Issue, apitest.EachHeadH1).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		return xid
	}
	before := setWrite()
	after := apitest.LastEventID(t, rig.Database)
	rig.Exec(t, `update check_state_serials set serial = serial + 1 where issue_key = $1`, rig.Issue)
	if held := apitest.MarksOf(t, rig.Database, rig.Issue); held != 0 {
		t.Fatalf("before repair: %d ordinary marks, want none", held)
	}
	repairs := 0
	(*core.CheckStatesHooksAfterComputeForTest(api.CheckStatesSettlerHooksForTest(rig.Settler))) = func(issue string) {
		if issue == rig.Issue {
			repairs++
		}
	}
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	api.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	api.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if repairs != 1 {
		t.Errorf("settles after only the publication serial advanced = %d, want exactly one", repairs)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Errorf("repair of unchanged states published %v, want no events", apitest.EventLines(events))
	}
	if got := setWrite(); got != before {
		t.Errorf("repair rewrote the unchanged set (transaction %s -> %s), want only the issue's publication stamp updated", before, got)
	}
}

func TestTheBacklogAProcessStartedWithIsQuietAndAChangeIsNot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WantEvents(t, "H1 appears", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the implementer's pass of k1 at H1", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})

	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)
	started := rig.NewSettler(t, "a process that starts after a release that withheld the event")
	if err := api.CheckStatesSettlerReadBacklogForTest(started, ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", apitest.EachHeadH1)
	first := settleBy(t, rig, started)
	apitest.WantEvents(t, "the first settle after the start", first,
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	wantQuiet(t, "the first settle after the start", first, true, false)

	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	again := settleBy(t, rig, started)
	apitest.WantEvents(t, "the settle of k1 stored with no event after the start", again, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	wantQuiet(t, "the settle of k1 stored with no event after the start", again, false)

	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	unread := settleBy(t, rig, rig.Settler)
	apitest.WantEvents(t, "the settle of a process that read no backlog", unread, apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	wantQuiet(t, "the settle of a process that read no backlog", unread, false)
}

// TestTheBacklogStaysQuietWhenItsFirstReadFails: a process starts with a state no event carried yet,
// and its first read of CI fails. The settle that reads it again publishes the state quietly, as the
// backlog it still is. It fails where the failed settle forgets the backlog.
func TestTheBacklogStaysQuietWhenItsFirstReadFails(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server at the head."))
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	wantCISuccess(t, "k3 at H1", testserver.SettleOwed(t, rig), apitest.EachHeadH1)
	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)

	started := rig.NewSettler(t, "a process that starts while CI cannot be read")
	if err := api.CheckStatesSettlerReadBacklogForTest(started, poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	evidence := (*api.CheckStatesSettlerEvidenceForTest(started))
	(*api.CheckStatesSettlerEvidenceForTest(started)) = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	rig.Owe(t, rig.Issue)
	if events := testserver.SettleOwedBy(t, rig.Database, started); len(events) != 0 {
		t.Fatalf("the settle whose CI read failed published %v, want nothing", apitest.EventLines(events))
	}
	(*api.CheckStatesSettlerEvidenceForTest(started)) = evidence
	rig.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.Issue)
	events := testserver.SettleOwedBy(t, rig.Database, started)
	wantCISuccess(t, "the settle that reads CI again", events, apitest.EachHeadH1)
	wantQuiet(t, "the settle that reads CI again", events, true)
}

// TestAHeadWhoseCICannotBeReadSilencesNoOtherHead: k3 passed at two heads. The read of H1's CI fails
// in the settle that reads a failure of the job at H2. H2 publishes its one no, and H1 publishes
// nothing and keeps its yes. It fails where a failed read counts for the check at every head.
func TestAHeadWhoseCICannotBeReadSilencesNoOtherHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server at the head."))
	for index, head := range []string{apitest.EachHeadH1, eachHeadH2} {
		rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, int64(901+index), "completed", "success", apitest.CiRunCompletedAt)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70+index, head, "open", rig.Issue)
	}
	apitest.WantEvents(t, "k3 at both heads", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "yes", Reason: ""})

	(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: (*api.CheckStatesSettlerEvidenceForTest(rig.Settler)), head: apitest.EachHeadH1}
	rig.Ci.Webhook(apitest.CiJobRepository, eachHeadH2, apitest.CheckStatesJob, 903, "completed", "failure", apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	rig.Owe(t, rig.Issue)
	apitest.WantEvents(t, "the settle that reads one head's failure and not the other's CI", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "no", Reason: "fail"})
	wantPublished(t, "after it", rig, "k3", apitest.CiJobRepository, apitest.EachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
}

func TestAReplacedHeadKeepsItsStateWhileCICannotBeRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesBlock("k3", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "CI builds the server at the head."))
	heads := []string{apitest.EachHeadH1, eachHeadH2}
	apitest.WriteHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, apitest.PrEventOf("opened", apitest.EachHeadH1, 0))
	apitest.WriteHeadOf(t, rig.Database, apitest.CiJobRepository, 70, rig.Issue, apitest.PushOf(apitest.EachHeadH1, eachHeadH2, 10))
	for index, head := range heads {
		rig.Ci.Webhook(apitest.CiJobRepository, head, apitest.CheckStatesJob, int64(901+index), "completed", "success", apitest.CiRunCompletedAt)
	}
	wantEventSet(t, "k3 at the replaced and the current head", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k3", Head: eachHeadH2, State: "yes", Reason: ""})

	evidence := (*api.CheckStatesSettlerEvidenceForTest(rig.Settler))
	(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = unreadCI{Reader: evidence}
	oweNow := func() {
		rig.Owe(t, rig.Issue)
		rig.Exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.Issue)
	}
	for range 2 {
		oweNow()
		apitest.WantEvents(t, "a settle that cannot read CI", testserver.SettleOwed(t, rig))
		for _, head := range heads {
			wantPublished(t, "a settle that cannot read CI", rig, "k3", apitest.CiJobRepository, head, stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}})
		}
	}

	(*api.CheckStatesSettlerEvidenceForTest(rig.Settler)) = evidence
	rig.Ci.Webhook(apitest.CiJobRepository, apitest.EachHeadH1, apitest.CheckStatesJob, 903, "completed", "failure", apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	oweNow()
	apitest.WantEvents(t, "the settle that reads CI again", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
}

func TestABacklogWaitsWhileAProcessOfAnotherBuildLives(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	apitest.WantEvents(t, "the implementer's pass of k1 at H1", testserver.SettleOwed(t, rig), apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""})
	rig.Exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.Issue)
	rig.Exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.Issue)
	rig.Exec(t, `insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'a-build-that-withholds-the-event', '{fingerprint}', now() + interval '1 hour', $1)`, store.OwnerLockProtocol)
	started := rig.NewSettler(t, "a process that starts while another build lives")
	if err := api.CheckStatesSettlerReadBacklogForTest(started, ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	after := apitest.LastEventID(t, rig.Database)
	api.CheckStatesSettlerPassForTest(started, ctx)
	if held := apitest.CheckStateEventsAfter(t, rig.Database, after); len(held) != 0 {
		t.Fatalf("a pass while a process of another build lives published %v, want nothing", apitest.EventLines(held))
	}
	if unpublished, err := api.HoldsCheckStatesToPublishForTest(ctx, rig.Database.Pool, rig.Issue); err != nil || !unpublished {
		t.Fatalf("%s holds a state no event published: %t (%v), want true", rig.Issue, unpublished, err)
	}
	rig.Exec(t, `delete from server_processes where commit = 'a-build-that-withholds-the-event'`)
	api.CheckStatesSettlerPassForTest(started, ctx)
	published := apitest.CheckStateEventsAfter(t, rig.Database, after)
	apitest.WantEvents(t, "the pass once every process serves this build", published,
		apitest.StateWant{Check: "k1", Head: apitest.EachHeadH1, State: "yes", Reason: ""}, apitest.StateWant{Check: "k2", Head: apitest.EachHeadH1, State: "no", Reason: "no_result"})
	wantQuiet(t, "the pass once every process serves this build", published, true, true)
}

func wantQuiet(t *testing.T, what string, got []apitest.CheckStatesEvent, want ...bool) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d events %v, want %d", what, len(got), apitest.EventLines(got), len(want))
	}
	for i, event := range got {
		if wire := wireQuiet(t, event); event.Payload.Quiet != want[i] || wire != want[i] {
			t.Fatalf("%s: %s is quiet %t in its payload and %t on the wire, want %t", what, event.Line(), event.Payload.Quiet, wire, want[i])
		}
	}
}

func wireQuiet(t *testing.T, event apitest.CheckStatesEvent) bool {
	t.Helper()
	var stored map[string]any
	if err := json.Unmarshal(event.Raw, &stored); err != nil {
		t.Fatalf("decode %s: %v", event.Raw, err)
	}
	return events.Quiet(model.Event{Type: model.CheckStateChangedEventType, Actor: event.Actor, Payload: stored})
}

func shownToFollowers(t *testing.T, got []apitest.CheckStatesEvent) []apitest.CheckStatesEvent {
	t.Helper()
	var shown []apitest.CheckStatesEvent
	for _, event := range got {
		if !wireQuiet(t, event) {
			shown = append(shown, event)
		}
	}
	return shown
}

func wantStoredSeqs(t *testing.T, what string, rig *testserver.CheckStatesRig, head string, want map[string]int64) {
	t.Helper()
	if got := storedSeqs(t, rig, head); !maps.Equal(got, want) {
		t.Fatalf("%s: the rows at %.6s name the seqs %v, want %v", what, head, got, want)
	}
}

func storedSeqs(t *testing.T, rig *testserver.CheckStatesRig, head string) map[string]int64 {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `
		select check_block_id, event_seq from check_states where issue_key = $1 and repo = $2 and head_sha = $3
		union all
		select '', event_seq from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
		rig.Issue, apitest.CiJobRepository, head)
	if err != nil {
		t.Fatalf("read the stored seqs at %.6s: %v", head, err)
	}
	seqs := map[string]int64{}
	for rows.Next() {
		var check string
		var seq int64
		if err := rows.Scan(&check, &seq); err != nil {
			t.Fatalf("read a stored seq at %.6s: %v", head, err)
		}
		seqs[check] = seq
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored seqs at %.6s: %v", head, err)
	}
	return seqs
}
