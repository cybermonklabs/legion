//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestALimitedMemberNamesOnlyARepositoryThatTheirWorkHas names repositories as a limited member, at their sign-in and with a
// token for one project: in a create, an import, a change and the preview of a close. They can name the default repository of a
// project that they see, and the one that a full member gave the issue or its parent. Every other one is refused in the same
// words, whether nobody knows it, another project has it or an issue that they see links to it, and nothing is stored. A link names
// a repository where it leads to a pull request or an issue of GitHub's, in each spelling that the server reads. Nor can they
// change the default repository of a project.
func TestALimitedMemberNamesOnlyARepositoryThatTheirWorkHas(t *testing.T) {
	t.Parallel()
	const seen, lent, linked, unknown = apitest.BrokerTestProject, "given/lent", "given/linked", "never/made"
	const sideDefault, unseenDefault = "side/tools", "unseen/kept"
	f := newLimitedCreates(t, false)
	testserver.SetDefaultRepository(t, f.Handler, limitedCreatorsOther, sideDefault)
	testserver.SetDefaultRepository(t, f.Handler, apitest.PrivateTestProject, unseenDefault)
	number := 100
	pull := func(repository string) string {
		number++
		return fmt.Sprintf("https://github.com/%s/pull/%d", repository, number)
	}
	f.inEachRowSecurityState(t, []string{atTheirSignIn, withTheirToken}, func(call limitedCreatorCall) {
		t := call.T
		given := call.Issue(t, seen, "A part whose repository a full member set", map[string]any{"repo": lent})
		path, held := "/api/"+call.version+"/issues/"+given, pull(linked)
		links := func(urls ...string) map[string]any {
			sent := []map[string]any{}
			for _, url := range urls {
				sent = append(sent, map[string]any{"url": url, "kind": "url"})
			}
			return map[string]any{"external_links": sent}
		}
		apitest.RequireTaken(t, "a full member's link", call.AsPerson(t, http.MethodPatch, path, links(held)), http.StatusOK)
		change := func(body map[string]any) *httptest.ResponseRecorder { return call.sendTo(http.MethodPatch, path, body) }
		preview := func(body map[string]any) *httptest.ResponseRecorder {
			body["status"], body["include_children"], body["dry_run"] = "done", true, true
			if call.version == "v1" {
				return call.sendTo(http.MethodPost, path+"/status-change", body)
			}
			return change(body)
		}

		others, defaults := []string{unknown, unseenDefault, linked}, []string{seenDefault}
		if slices.Contains(call.unseen, call.others) {
			others = append(others, sideDefault)
		} else {
			defaults = append(defaults, sideDefault)
		}
		names := map[string]func(repository string) *httptest.ResponseRecorder{
			"a create's repo": func(r string) *httptest.ResponseRecorder { return call.send(map[string]any{"repo": r}) },
			"a create's repo under a parent that has another": func(r string) *httptest.ResponseRecorder {
				return call.send(map[string]any{"repo": r, "parent": given})
			},
			"an import by its number":      func(r string) *httptest.ResponseRecorder { return call.send(map[string]any{"external": r + "#8"}) },
			"an import by its address":     func(r string) *httptest.ResponseRecorder { return call.send(map[string]any{"external": pull(r)}) },
			"a change of repo":             func(r string) *httptest.ResponseRecorder { return change(map[string]any{"repo": r}) },
			"a new link to a pull request": func(r string) *httptest.ResponseRecorder { return change(links(held, pull(r))) },
			"a preview with another repo":  func(r string) *httptest.ResponseRecorder { return preview(map[string]any{"repo": r}) },
			"a preview with a new link":    func(r string) *httptest.ResponseRecorder { return preview(links(held, pull(r))) },
		}
		for what, spelled := range map[string]string{
			"an issue":                  "https://github.com/%s/issues/8",
			"www.":                      "https://www.github.com/%s/pull/8",
			"a port":                    "https://github.com:443/%s/pull/8",
			"http":                      "http://github.com/%s/pull/8",
			"a page behind the number":  "https://github.com/%s/pull/8/files",
			"a query behind the number": "https://github.com/%s/pull/8?w=1#discussion",
			"a user, capitals and .git": "HTTPS://someone@GitHub.com/%s.git/Pull/8",
		} {
			names["a new link with "+what] = func(r string) *httptest.ResponseRecorder { return change(links(held, fmt.Sprintf(spelled, r))) }
		}
		for what, name := range names {
			words := ""
			for _, repository := range others {
				before := call.stored(t)
				answer := name(repository)
				if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != apicode.InvalidIssue.Name() {
					t.Errorf("%s, %s: %d %s, want 400 %s", what, repository, answer.Code, answer.Body, apicode.InvalidIssue.Name())
				}
				if words == "" {
					words = answer.Body.String()
				}
				if got := answer.Body.String(); got != words {
					t.Errorf("%s, %s: %s, want what %s gets: %s", what, repository, got, unknown, words)
				}
				if after := call.stored(t); after != before {
					t.Errorf("%s, %s: the refusal wrote rows: %s, before %s", what, repository, after, before)
				}
			}
		}

		for _, repository := range defaults {
			call.created("a create with the default repository "+repository, map[string]any{"repo": repository})
			call.created("an import from the default repository "+repository, map[string]any{"external": pull(repository)})
		}
		call.created("a create with its parent's repository", map[string]any{"repo": lent, "parent": given})
		call.created("an import from its parent's repository", map[string]any{"external": pull(lent), "parent": given})
		apitest.RequireTaken(t, "an import that an issue they see has already", call.send(map[string]any{"external": held}), http.StatusOK)
		for _, allowed := range []struct {
			what string
			send func(map[string]any) *httptest.ResponseRecorder
			body map[string]any
		}{
			{"a preview with the issue's own repository", preview, map[string]any{"repo": lent}},
			{"a preview with a link to the issue's own repository", preview, links(held, pull(lent))},
			{"a change to the repository that the issue has", change, map[string]any{"repo": lent}},
			{"a change to the links that the issue has", change, links(held)},
			{"new links to the issue's repository, to a default one and outside GitHub", change, links(held, pull(lent), pull(seenDefault), "https://example.com/given/linked/pull/8")},
			{"new links to pages of GitHub that name no pull request and no issue", change, links(held, "https://github.com/"+unknown,
				"https://github.com/"+unknown+"/commit/7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a", "https://github.com/"+unknown+"/tree/main", "https://github.com/"+unknown+"/blob/main/pull/8")},
			{"a change that takes the links away", change, links()},
			{"a change to a default repository", change, map[string]any{"repo": seenDefault}},
		} {
			apitest.RequireTaken(t, allowed.what, allowed.send(allowed.body), http.StatusOK)
		}
		for what, body := range map[string]map[string]any{"the repository that the issue had": {"repo": lent}, "the link that it had": links(held)} {
			apitest.RequireRefused(t, change(body), http.StatusBadRequest, apicode.InvalidIssue.Name())
			apitest.RequireTaken(t, what+", by a full member", call.AsPerson(t, http.MethodPatch, path, body), http.StatusOK)
		}

		for _, setting := range []struct {
			method, path string
			body         map[string]any
		}{
			{http.MethodPut, "/api/v1/projects/" + seen + "/default-repository", map[string]any{"repo": unknown}},
			{http.MethodPatch, "/api/v2/projects/" + seen, map[string]any{"default_repository": unknown}},
		} {
			if answer := call.sendTo(setting.method, setting.path, setting.body); answer.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d %s, want 403", setting.method, setting.path, answer.Code, answer.Body)
			}
		}
		if still := apitest.CountRows(t, f.Database, `select count(*) from projects where key = $1 and default_repo = $2`, seen, seenDefault); still != 1 {
			t.Errorf("the default repository of %s is no longer %s", seen, seenDefault)
		}
		issue := apitest.DecodeBody[model.Issue](t, call.AsPerson(t, http.MethodGet, "/api/v2/issues/"+given, nil))
		if issue.Repo == nil || *issue.Repo != lent {
			t.Errorf("%s has the repository %v, want %s", given, issue.Repo, lent)
		}
	})
}
