//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
)

func createProofCensus(t *testing.T, routes []core.ApiRouteForTest, fixtures, calls []createProofFixture) {
	t.Helper()
	byRoute := map[string][]createProofFixture{}
	seen := map[string]bool{}
	for _, fixture := range fixtures {
		name := fixture.Route + "/" + fixture.Variant
		if seen[name] {
			t.Errorf("duplicate create fixture %s", name)
		}
		seen[name] = true
		if fixture.Setup == nil && fixture.SetupBroker == nil || len(fixture.Stores) == 0 || fixture.Status < 200 || fixture.Status >= 300 {
			t.Errorf("invalid successful-create fixture %s", name)
		}
		stored := 0
		for _, rows := range fixture.Stores {
			stored += rows
		}
		if stored == 0 && fixture.NoCreation == "" {
			t.Errorf("fixture %s stores nothing and does not say why it is no creation", name)
		}
		if (fixture.ExpectEvents == nil) == (fixture.EventAbsence == "") {
			t.Errorf("create fixture %s must set exactly one of ExpectEvents and EventAbsence", name)
		}
		byRoute[fixture.Route] = append(byRoute[fixture.Route], fixture)
	}
	for name, reason := range createProofNonCreatingSteps {
		found := false
		for _, step := range testserver.TourSteps() {
			if step.Method+" "+step.Pattern+": "+step.Name == name {
				found = true
				break
			}
		}
		if !found || reason == "" {
			t.Errorf("noncreating tour step %s has no mounted fixture or reason", name)
		}
		t.Logf("keyed-create-noncreating-variant %s: %s", name, reason)
	}
	called := map[string][]createProofFixture{}
	for _, call := range calls {
		called[call.Route] = append(called[call.Route], call)
	}
	noncreates := createProofNonCreates()
	mounted := map[string]bool{}
	keyed, creates := 0, 0
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		mounted[name] = true
		keyed++
		entry := map[string]any{"route": name}
		cases := byRoute[name]
		switch {
		case len(cases) > 0:
			creates++
			entry["classification"] = "create"
			var variants []map[string]any
			creating := false
			for _, fixture := range cases {
				creating = creating || fixture.NoCreation == ""
				variants = append(variants, map[string]any{"variant": fixture.Variant, "status": fixture.Status, "stores": fixture.Stores, "no_creation": fixture.NoCreation, "expects_events": fixture.ExpectEvents != nil, "event_absence": fixture.EventAbsence})
			}
			entry["fixtures"] = variants
			if !creating {
				t.Errorf("%s has only cases that create nothing", name)
			}
			if noncreates[name] != "" {
				t.Errorf("%s is both a create and an exclusion", name)
			}
		case noncreates[name] != "":
			entry["classification"], entry["reason"] = "noncreate", noncreates[name]
			if len(called[name]) == 0 {
				t.Errorf("no call of the excluded route %s shows that it creates nothing", name)
			}
		default:
			entry["classification"] = "UNACCOUNTED"
			t.Errorf("keyed route %s has neither a successful semantic-create fixture nor an explicit noncreate reason", name)
		}
		for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			if !slices.ContainsFunc(slices.Concat(cases, called[name]), func(sent createProofFixture) bool { return sent.Arm == arm }) {
				t.Errorf("%s takes the body %q, which has neither a case nor a call that shows that it creates nothing", name, arm)
			}
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("keyed-create-census %s", encoded)
	}
	for _, name := range slices.Sorted(maps.Keys(byRoute)) {
		if !mounted[name] {
			t.Errorf("create fixture names an absent or unkeyed route %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(noncreates)) {
		if !mounted[name] {
			t.Errorf("noncreate census names an absent or unkeyed route %s", name)
		}
	}
	if creates == 0 || keyed == 0 {
		t.Fatal("the full registry census accounted for no keyed creates")
	}
	t.Logf("keyed-create-census-summary %s", fmt.Sprintf(`{"keyed_routes":%d,"create_routes":%d,"fixtures":%d}`, keyed, creates, len(fixtures)))
}

var createProofNonCreatingArms = map[string]map[string]string{
	"PUT /api/v2/credential-requests/{id}/state": {
		"denied": "denies the existing broker request; no credential is minted",
	},
}

func createProofNonCreates() map[string]string {
	return map[string]string{
		"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report": "completes the existing removal request with subscription.removed; for an issue's or a document's request it records the reporting session in issue_sessions, and for an artifact's own removal it records none",
		"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":           "ends the wait that it names: an ask's wait appends workflow.wait.acknowledged and a task's wait appends workflow.task.changed; no new wait is declared",
		"POST /api/v1/credential-requests/machine-lookup":                        "lookupMachineCredential reads an existing broker request by confirmation code",
		"POST /api/v1/credential-requests/{id}/deny":                             "denyCredentialRecord denies the existing broker request; approval is separately classified",
		"POST /api/v1/issues/{key}/claim":                                        "claimIssue sets an existing issue's holder; claim state is not another issue or work record",
		"POST /api/v1/issues/{key}/nodes/{id}/settle":                            "sets a state tuple on an existing node and appends no event",
		"POST /api/v1/issues/{key}/nodes/{id}/state":                             "sets a state tuple on an existing node or subtree without creating a node",
		"POST /api/v1/issues/{key}/results/dry-run":                              "result dry-run validates and renders without a check_results insert",
		"POST /api/v1/machine-logins/{id}/revoke":                                "revokeMachineLogin revokes the existing login and enrolled sessions",
		"POST /api/v1/markdown/file-round-trip":                                  "file parse/render computation; no document, version, or domain record",
		"POST /api/v1/markdown/round-trip":                                       "Markdown parse/render computation; no document, version, or domain record",
		"POST /api/v1/me/inbox/dismiss":                                          "dismissInbox writes caller bookkeeping on existing threads",
		"POST /api/v1/me/inbox/dismiss-by-type":                                  "dismissInboxByType writes caller bookkeeping on existing thread types",
		"POST /api/v1/me/inbox/read":                                             "markInboxRead writes caller positions and reply-read marks on existing threads",
		"POST /api/v1/me/inbox/read-by-type":                                     "markInboxReadByType writes caller positions on existing thread types",
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":                 "accepts the existing delivery attempt; no new attempt or reply",
		"POST /api/v1/projects/{key}/related":                                    "answerRelated computes related items without issue/ask/suggestion/related_checks creation; term statistics are derived bookkeeping",
		"POST /api/v1/signins/{id}/revoke":                                       "revokes the existing sign-in and tokens without minting replacements",
		"PATCH /api/v1/artifacts/{id}":                                           "renames the existing document while retaining its id, slug, content, and versions",
		"PATCH /api/v1/me/agent-tokens/{id}":                                     "updateAgentTokenScopesFrom changes existing token scopes while retaining identity and expiry",
		"PATCH /api/v1/priorities/{id}":                                          "changes attributes of the existing priority; the owner and title tuples are their history",
		"POST /api/v1/agents/{session_id}/interrupts":                            "createAgentInterrupt stops an existing turn and withdraws existing attempts; withdrawal receipts are not new messages",
		"POST /api/v1/artifacts/{id}/restores":                                   "restoreArtifact always refuses RESTORE_NOT_AVAILABLE without marks, asks, versions, or events",
		"POST /api/v1/issues/{key}/result-carries/dry-run":                       "dryRunResultCarry renders without a result or event insert",
		"POST /api/v2/agents/{session_id}/interrupts":                            "createAgentInterrupt stops an existing turn and withdraws existing attempts; withdrawal receipts are not new messages",
		"POST /api/v2/artifacts/{id}/restores":                                   "restoreArtifact always refuses RESTORE_NOT_AVAILABLE without marks, asks, versions, or events",
		"POST /api/v2/issues/{key}/result-carries/dry-run":                       "dryRunResultCarry renders without a result or event insert",
		"POST /api/v2/issues/{key}/results/dry-run":                              "result dry-run validates and renders without a check_results insert",
		"POST /api/v2/issues/{key}/tasks/{task}/release/open":                    "opens the existing closed task for a fresh take; its slot and its launches keep their rows",
		"POST /api/v2/machine-login-lookups":                                     "lookupMachineLoginV2 reads an existing broker request and explicitly writes nothing",
		"POST /api/v2/markdown-file-round-trips":                                 "file parse/render computation; no document, version, or domain record",
		"POST /api/v2/markdown-round-trips":                                      "Markdown parse/render computation; no document, version, or domain record",
		"POST /api/v2/projects/{key}/related-searches":                           "answerRelated computes related items without issue/ask/suggestion/related_checks creation",
		"PATCH /api/v2/artifacts/{id}":                                           "renames the existing document while retaining its id, slug, content, and versions",
		"PATCH /api/v2/me/agent-tokens/{id}":                                     "updateAgentTokenScopesFrom changes existing token scopes while retaining identity and expiry",
		"PATCH /api/v2/me/marks":                                                 "writes the caller's own read positions, snoozes, pins and dismissals of existing objects",
		"PATCH /api/v2/me/marks/{kind}/{id}":                                     "writes the caller's own read position, snooze, pin or dismissal of the named object",
		"PATCH /api/v2/priorities/{id}":                                          "changes attributes of the existing priority; the owner and title tuples are their history",
		"PATCH /api/v2/projects/{key}":                                           "replaces settings of the existing project; no project, issue, document, or source creation",
		"PUT /api/v2/going-requests/{id}/cancellation":                           "stops the existing answer; creates no Going request or run",
		"PUT /api/v2/going-runs/{id}/state":                                      "stops the existing run and releases its lease; one going_run_events row records the transition",
		"PUT /api/v2/issues/{key}/claim":                                         "sets the existing issue's holder; an identical holder claim writes nothing",
		"PUT /api/v2/issues/{key}/nodes/{id}/state":                              "sets a state tuple on an existing node or subtree without creating a node",
		"PUT /api/v2/members/{email}":                                            "updates member_kind only on an existing people row; unknown person is refused",
		"PUT /api/v2/messages/{id}/deliveries/{attempt}/state":                   "accepts the named existing delivery attempt without another attempt or reply",
		"PUT /api/v2/projects/{key}/access":                                      "changes the visibility or owner of an existing project; project_access_changes and project_privacy_preparations record that change",
		"PUT /api/v2/settings/new-issue":                                         "replaces deployment defaults; singleton persistence does not file an issue",
		"DELETE /api/v2/artifacts/{id}":                                          "removes the untouched existing document and appends artifact.removed without replacement; a state tuple marks its node",
		"DELETE /api/v2/comments/{id}/followers/{session_id}":                    "ends a session's follow of the thread; the leave of a session that never followed it is recorded, and is no follow",
		"DELETE /api/v2/asks/{id}/followers/{session_id}":                        "removes the existing ask-follow relation",
		"DELETE /api/v2/issues/{key}/claim":                                      "releases existing claim; already unclaimed issue writes nothing",
		"DELETE /api/v2/machine-logins/{id}":                                     "revokes existing login and enrolled sessions",
		"DELETE /api/v2/agent-tokens/{id}":                                       "an administrator revokes an existing token, which keeps its identity, its owner and its first revoked_at",
		"DELETE /api/v2/me/agent-tokens/{id}":                                    "revokes existing token while retaining identity and first revoked_at",
		"DELETE /api/v2/me/github-account":                                       "ends existing GitHub generation and clears tokens/proofs without replacement",
		"DELETE /api/v2/me/push-subscriptions/{id}":                              "removes the existing browser endpoint registration",
		"DELETE /api/v2/me/signins/{id}":                                         "ends existing sign-in and tokens without replacement",
		"DELETE /api/v2/priorities/{id}":                                         "marks the existing priority gone with a state tuple; facts and events are its history",
		"DELETE /api/v2/projects/{key}/access/persons/{email}":                   "removes existing access relation; revocation obligations are bookkeeping",
		"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":      "removes existing source and projected components without replacement",
		"DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}":              "removes the existing source without replacement",
		"DELETE /api/v2/settings/new-issue":                                      "removes stored defaults so environment defaults apply; no issue creation",
	}
}
