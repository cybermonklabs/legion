//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheV2IssueReadsIncludedMembersStayWithTheReadersOfAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := rig.Issue(t, apitest.PrivateTestProject, "Private work with a pull request", map[string]any{"spec": "# Spec\n\nOne.\n"})
	at := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{
		Repo: "acme/private-work", Number: 41, State: "open", Issue: key, Url: "https://github.com/acme/private-work/pull/41", EventAt: &at,
	})
	rig.MakePrivate(t)

	const query = "?include=pull_request,approval_gate,conversation_nodes"
	for _, row := range []struct {
		query string
		want  bool
	}{{"", false}, {query, true}} {
		inside := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+key+row.query, nil)
		apitest.RequireTaken(t, "read the private issue as its project's owner", inside, http.StatusOK)
		read := apitest.DecodeBody[map[string]any](t, inside)
		for _, member := range []string{"pull_request", "approval_gate", "conversation_nodes"} {
			if _, held := read[member]; held != row.want {
				t.Errorf("the owner's read with the query %q carries %s: %t, want %t; body %s", row.query, member, held, row.want, inside.Body.String())
			}
		}
	}

	outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+key+query, nil)
	missing := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+apitest.MissingIssue+query, nil)
	want := strings.ReplaceAll(missing.Body.String(), apitest.MissingIssue, key)
	if outside.Code != http.StatusNotFound || missing.Code != http.StatusNotFound || outside.Body.String() != want {
		t.Errorf("a reader without the project gets %d %s, want the 404 of an issue that does not exist, %s",
			outside.Code, outside.Body.String(), want)
	}
}
