//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestIssueTreeProjectsGeneratedCommentTextBeforeItsTree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent})
	local := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	heading := fmt.Sprintf("Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s", parent, issuekit.StatusChangeRuleSentenceForTest)
	localLine := "- " + local + " moved from `in_progress` to `done` (`include_children`)"
	body := heading + "\n\n- " + hidden + " moved from `triage` to `done` (`include_children`)\n" + localLine
	comment := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	rig.MakePrivate(t)
	path := "/api/v2/issues/" + parent + "/tree"
	for _, authorized := range []bool{false, true} {
		for _, trees := range []bool{false, true} {
			t.Run(fmt.Sprintf("authorized=%t/trees=%t", authorized, trees), func(t *testing.T) {
				request := rig.Caller.Presenting(t, http.MethodGet, path, apitest.ScopedToken, nil)
				if authorized {
					request = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.BrokerTestPerson)
				}
				if trees {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := rig.Serve(request)
				apitest.RequireTaken(t, "read the issue tree", response, http.StatusOK)
				answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
				found := false
				for _, node := range answer.Nodes {
					if node.Kind != "comment" || node.ID != comment {
						continue
					}
					found = true
					if authorized {
						if node.Text != body {
							t.Errorf("authorized comment text = %q, want %q", node.Text, body)
						}
					} else if strings.Contains(node.Text, hidden) || strings.Contains(node.Text, "triage") || !strings.Contains(node.Text, localLine) {
						t.Errorf("restricted comment text discloses a private child or loses the visible move: %q", node.Text)
					}
					if !trees {
						if len(node.TextTree) != 0 {
							t.Errorf("comment has a tree without the header: %s", node.TextTree)
						}
						continue
					}
					want := pmdoc.DisplayJSONWithout(node.Text, pmdoc.DisplayBody, nil)
					if !bytes.Equal(apitest.SameShape(t, json.RawMessage(node.TextTree)), apitest.SameShape(t, want)) {
						t.Errorf("tree = %s, want the displayed projected text %s", node.TextTree, want)
					}
					if !authorized && bytes.Contains(node.TextTree, []byte(hidden)) {
						t.Errorf("tree names the private child: %s", node.TextTree)
					}
				}
				if !found {
					t.Fatalf("tree omits the generated comment %s", comment)
				}
			})
		}
	}
}
