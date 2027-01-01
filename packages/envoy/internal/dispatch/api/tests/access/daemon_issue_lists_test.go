//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestAProjectsDaemonListsTheSameIssuesOnBothVersions(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	const restricted, label = "restricted-owner-of-a-daemon@example.com", "legion"
	testserver.SeedMember(t, reads.Rig.Database, reads.Rig.Deps, restricted, "restricted", "")
	for _, key := range []string{reads.Hidden.Issue, reads.HiddenChild, reads.Seen.Issue, reads.waitingChild, reads.belowHidden} {
		apitest.RequireTaken(t, "label "+key, reads.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"labels": []string{label}}), http.StatusOK)
	}

	caller := testserver.NewBrokerCaller(t)
	type reader struct {
		name, token, project, asOnV1 string
		daemon                       bool
	}
	readers := []reader{}
	for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
		for _, person := range []struct{ kind, email string }{{"plain", apitest.SightOutsider}, {"restricted", restricted}} {
			daemon := testserver.LiveDaemonTokenOf(caller.Jkt, project)
			daemon.Person = person.email
			of := reader{"the daemon of " + project + " for a " + person.kind + " member", "daemon-" + project + "-" + person.kind, project, "daemon-" + project + "-plain", true}
			reads.Rig.Broker.Says(of.token, daemon)
			readers = append(readers, of)
		}
	}
	agent := apitest.LiveNamedToken(caller.Jkt)
	agent.Person, agent.Projects = apitest.SightOutsider, []string{apitest.SightHidden}
	reads.Rig.Broker.Says("agent-that-names-hidden", agent)
	readers = append(readers, reader{"an agent that names HIDDEN for a plain member", "agent-that-names-hidden", apitest.SightHidden, "agent-that-names-hidden", false})

	get := func(t *testing.T, token, target string) *httptest.ResponseRecorder {
		t.Helper()
		return reads.Rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
	}
	walk := func(t *testing.T, of reader, target string) []string {
		t.Helper()
		keys := []string{}
		for target != "" {
			answer := get(t, of.token, target)
			apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
			keys = append(keys, listedIssueKeys(apitest.DecodeAnswer[struct {
				Items []displaymodel.IssueSummary `json:"items"`
			}](t, answer.Body.Bytes()).Items)...)
			target = ""
			if strings.Contains(strings.Join(answer.Header().Values("Link"), " "), `rel="next"`) {
				target, _ = apitest.NextTargetOf(t, answer)
			}
		}
		return keys
	}

	for _, of := range readers {
		t.Run(of.name, func(t *testing.T) {
			for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
				for _, list := range []string{
					"project=" + project,
					"project=" + project + "&label=" + label + "&status=triage&status=todo",
					"parent=" + reads.Seen.Issue,
					"project=" + project + "&parent=" + reads.Seen.Issue,
				} {
					if of.token != of.asOnV1 {
						if refused := get(t, of.token, "/api/v1/issues?"+list); refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "RESTRICTED_MEMBER") {
							t.Fatalf("GET /api/v1/issues?%s answers %d %.200s, want 403 RESTRICTED_MEMBER", list, refused.Code, refused.Body)
						}
					}
					first := get(t, of.asOnV1, "/api/v1/issues?"+list)
					apitest.RequireTaken(t, "GET /api/v1/issues?"+list, first, http.StatusOK)
					want := listedIssueKeys(apitest.DecodeAnswer[[]displaymodel.IssueSummary](t, first.Body.Bytes()))
					if of.token != of.asOnV1 {
						want = slices.DeleteFunc(want, func(key string) bool { return !strings.HasPrefix(key, of.project+"-") })
					}
					if own := of.daemon && of.project == project; own && !slices.ContainsFunc(want, func(key string) bool { return strings.HasPrefix(key, project+"-") }) {
						t.Fatalf("GET /api/v1/issues?%s names %v, want an issue of the daemon's own %s", list, want, project)
					}
					if seesHidden := of.daemon && of.project == apitest.SightHidden; !seesHidden &&
						slices.ContainsFunc(want, func(key string) bool { return strings.HasPrefix(key, apitest.SightHidden+"-") }) {
						t.Fatalf("GET /api/v1/issues?%s names %v, want no issue of %s", list, want, apitest.SightHidden)
					}
					for _, form := range []string{"limit=250", "limit=20&include=steps", "limit=250&continuation=true", "limit=1&continuation=true", "limit=1&continuation=true&include=steps"} {
						target := "/api/v2/issues?" + list + "&" + form
						if got := walk(t, of, target); !slices.Equal(got, want) {
							t.Errorf("GET %s names %v, want what /api/v1/issues?%s names: %v", target, got, list, want)
						}
					}
				}
			}
		})
	}
}
