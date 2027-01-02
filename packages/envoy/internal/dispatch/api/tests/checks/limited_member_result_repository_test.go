//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestALimitedMembersResultAsksGitHubOnlyAboutARepositoryThatTheirWorkHas records results of a check as a limited member, and
// tries them. They can't name another repository on the issue, so the server doesn't ask GitHub about it, and a commit that it
// holds is refused like one that nobody has. Once a full member links a pull request of it, the same result is recorded.
func TestALimitedMembersResultAsksGitHubOnlyAboutARepositoryThatTheirWorkHas(t *testing.T) {
	t.Parallel()
	const own, other, member = "acme/widgets", "acme/vault", apitest.AccessRestricted
	const kept, nowhere = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a", "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
	linked := &apitest.LinkedGitHub{
		Held:  map[string][]string{other: {kept}},
		Pulls: map[string]string{other + "#7": "open"},
		Heads: map[string]int{},
	}
	handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, linked, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "RELL", own, "A check of a limited member").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	testserver.SeedMember(t, database, deps, member, "restricted", "RELL")
	links := map[string]any{"external_links": []map[string]any{{"url": "https://github.com/" + other + "/pull/7", "kind": "url"}}}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + issue
		for what, body := range map[string]map[string]any{"repo": {"repo": other}, "a link": links} {
			if answer := apitest.DispatchRequest(t, handler, http.MethodPatch, path, body, member); answer.Code != http.StatusBadRequest {
				t.Errorf("%s: a change of %s to another repository answers %d %s, want 400", version, what, answer.Code, answer.Body)
			}
		}
		for _, route := range []string{path + "/results", path + "/results/dry-run"} {
			answers := map[string]string{}
			for _, commit := range []string{kept, nowhere} {
				answer := apitest.DispatchRequest(t, handler, http.MethodPost, route, apitest.ResultBody("k1", "pass", commit, nil), member)
				if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != apicode.ResultCommitUnknown.Name() {
					t.Errorf("%s at %s: %d %s, want 400 %s", route, commit, answer.Code, answer.Body, apicode.ResultCommitUnknown.Name())
				}
				answers[commit] = strings.ReplaceAll(answer.Body.String(), commit, "<commit>")
			}
			if answers[kept] != answers[nowhere] || strings.Contains(answers[kept], other) {
				t.Errorf("%s at a commit of another repository: %s, want what one that nobody has gets, %s", route, answers[kept], answers[nowhere])
			}
		}
	}
	asked := func(repository string) bool {
		linked.Mu.Lock()
		defer linked.Mu.Unlock()
		return slices.ContainsFunc(linked.Served, func(request string) bool { return strings.Contains(request, "/repos/"+repository+"/") })
	}
	if !asked(own) || asked(other) {
		t.Errorf("the server asked GitHub about %s: %t, and about %s: %t, want the first alone", own, asked(own), other, asked(other))
	}

	apitest.RequireTaken(t, "a full member's link", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, links, "alice"), http.StatusOK)
	apitest.RequireTaken(t, "the same result after it", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		apitest.ResultBody("k1", "pass", kept, nil), member), http.StatusCreated)
	if !asked(other) {
		t.Errorf("the server didn't ask GitHub about %s after a full member linked its pull request", other)
	}
}
