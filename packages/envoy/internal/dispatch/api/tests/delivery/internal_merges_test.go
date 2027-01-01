//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestEachKindOfTheMergesAnswersAsItsOwnRead reads each kind at /api/internal/merges and at the address
// that it takes the place of, as callers whom the two rules of sight tell apart: a restricted member is
// refused the kinds that name no issue, and answered the changes without the issues of a hidden project.
func TestEachKindOfTheMergesAnswersAsItsOwnRead(t *testing.T) {
	t.Parallel()
	const repo, staged, day = "acme/widgets", "cybermonklabs/legion", "2026-12-07"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{repo}},
	})
	apitest.SeedHubSettings(t, rig.Database)
	apitest.SeedPeople(t, rig.Database, "alice", "bob", "robin")
	for number, project := range map[int]string{907101: "VAULT", 907102: "HUB"} {
		issue := testserver.CreateTestIssue(t, rig.Handler, project, "Work of "+project)
		commit := fmt.Sprintf("%040d", number)
		apitest.WriteHeadOnBase(t, rig.Database, repo, number, commit, "open", issue, "main")
		apitest.SeedExec(t, rig.Database, "a decision", `insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable)
			values ($1, $2, $3, 'push', 'github', $3, '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z', 'held', true, 'MERGEABLE')`, repo, number, commit)
		apitest.SeedExec(t, rig.Database, "a label write", `insert into merge_window_label_writes
			(repo, number, head, action, written_at, outcome) values ($1, $2, $3, 'add', '2026-12-07T10:00:06Z', 'written')`, repo, number, commit)
		apitest.SeedExec(t, rig.Database, "a change of a design gate", `insert into design_gate_changes (issue, changed_at) values ($1, '2026-12-07T11:00:00Z')`, issue)
	}
	stagingDayRow(t, rig.Database, staged, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), nil)
	apitest.SeedExec(t, rig.Database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	apitest.SeedExec(t, rig.Database, "robin made restricted", `update people set member_kind = 'restricted' where email = 'robin'`)

	caller := testserver.NewBrokerCaller(t)
	publisher := apitest.ReadOnlyToken(caller.Jkt)
	publisher.Service = "legion-full-suite-publisher"
	rig.Broker.Says("the-publishers-token", publisher)
	rig.Broker.Says("a-read-only-token", apitest.ReadOnlyToken(caller.Jkt))
	person := func(login string) func(string) *http.Request {
		return func(target string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		}
	}
	token := func(token string) func(string) *http.Request {
		return func(target string) *http.Request { return caller.Presenting(t, http.MethodGet, target, token, nil) }
	}
	callers := map[string]func(string) *http.Request{
		"alice, who sees both projects": person("alice"), "bob, who sees HUB alone": person("bob"), "robin, a restricted member": person("robin"),
		"a caller with no credential": person(""), "a read-only token": token("a-read-only-token"), "the staging publisher": token("the-publishers-token"),
	}
	inRepo, inStaged, onDay := "repo="+repo+"&day="+day, "repo="+staged+"&day="+day, "day="+day
	answered := map[string]int{}
	for _, read := range []struct{ kind, old, query string }{
		{"groups", "merge-bot/groups", inStaged}, {"journal", "merge-bot/journal", inStaged}, {"journal", "merge-bot/journal", inStaged + "&drain_ids=true"},
		{"shadow", "merge-bot/shadow", inStaged}, {"staging", "merge-bot/staging", inStaged}, {"staging", "merge-bot/staging", inStaged + "&by=ended"},
		{"decisions", "merge-window/decisions", inRepo}, {"labels", "merge-window/labels", inRepo},
		{"design_gate_changes", "design-gate-changes", onDay}, {"workflow_changes", "workflow-changes", onDay},
		{"labels", "merge-window/labels", "repo=" + repo + "&day=bad"}, {"labels", "merge-window/labels", onDay},
	} {
		for name, request := range callers {
			old, now := httptest.NewRecorder(), httptest.NewRecorder()
			rig.Handler.ServeHTTP(old, request("/api/v2/"+read.old+"?"+read.query))
			rig.Handler.ServeHTTP(now, request("/api/internal/merges?kind="+read.kind+"&"+read.query))
			if old.Code != now.Code || apitest.RefusalCode(old.Body.Bytes()) != apitest.RefusalCode(now.Body.Bytes()) {
				t.Errorf("%s reads %s?%s: the old address answers %d %s, and the internal one %d %s", name, read.kind, read.query, old.Code, old.Body, now.Code, now.Body)
				continue
			}
			if old.Code != http.StatusOK {
				continue
			}
			if was, is := withoutClock(old.Body.Bytes()), withoutClock(now.Body.Bytes()); was != is {
				t.Errorf("%s reads %s?%s: the old address answers %s, and the internal one %s", name, read.kind, read.query, was, is)
			}
			if strings.Contains(now.Body.String(), `:[{`) {
				answered[read.kind]++
			}
		}
	}
	for _, kind := range []string{"staging", "decisions", "labels", "design_gate_changes"} {
		if answered[kind] == 0 {
			t.Errorf("no caller got a record of %s, so its answer was not compared", kind)
		}
	}
	apitest.RequireRefused(t, rig.Serve(person("alice")("/api/internal/merges?"+inRepo)), http.StatusBadRequest, "INVALID_KIND")
	apitest.RequireRefused(t, rig.Serve(person("alice")("/api/internal/merges?kind=design_gate_changes&"+inRepo)), http.StatusBadRequest, "INVALID_QUERY")
}
