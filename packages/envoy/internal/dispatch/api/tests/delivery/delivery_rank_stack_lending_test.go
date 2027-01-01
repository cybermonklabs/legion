//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
)

func TestDeliveryRankOrderAnswersTheStackLendingTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	b1 := rig.Issue(t, apitest.BrokerTestProject, "Lower layer", nil)
	b2 := rig.Issue(t, apitest.BrokerTestProject, "Upper layer", nil)
	other := rig.Issue(t, apitest.BrokerTestProject, "Lower layer no request names", nil)
	const hiddenTitle = "Private upper layer"
	h := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, nil)
	rig.MakePrivate(t)
	const stranger = "bob@example.com"
	apitest.SeedExec(t, rig.Database, "a full member with no access to the private project", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, stranger)
	passAt := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	apitest.SeedExec(t, rig.Database, "the merge window's stored stack lending", `
		insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		  ('acme/widgets', 1, $1, 2, $2, 7, 'main', $4),
		  ('acme/widgets', 6, $1, 3, $3, 7, 'main', $4),
		  ('acme/other', 4, $5, 5, $1, 9, 'trunk', $4)
	`, b1, b2, h, passAt, other)
	fromB2 := deliveryrank.StackLending{Issue: b1, PullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 1},
		Lender: b2, LenderPullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 2},
		Stack: deliveryrank.StackRef{Repository: "acme/widgets", Number: 7, Trunk: "main"}, PassAt: passAt}
	fromH := deliveryrank.StackLending{Issue: b1, PullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 6},
		Lender: h, LenderPullRequest: deliveryrank.PullRequestRef{Repository: "acme/widgets", Number: 3},
		Stack: deliveryrank.StackRef{Repository: "acme/widgets", Number: 7, Trunk: "main"}, PassAt: passAt}
	request := issues.DeliveryRankOrderRequestForTest{Issues: []string{b2, b1}}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		for _, caller := range []struct {
			name    string
			send    func(t *testing.T) *httptest.ResponseRecorder
			readsH  bool
			lending []deliveryrank.StackLending
		}{
			{"a token that names the public project alone", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, request)
			}, false, []deliveryrank.StackLending{fromB2}},
			{"an unscoped person with no access to the private project", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, request, "", ""), stranger))
			}, false, []deliveryrank.StackLending{fromB2}},
			{"the private project's owner", func(t *testing.T) *httptest.ResponseRecorder {
				return rig.AsPerson(t, http.MethodPost, path, request)
			}, true, []deliveryrank.StackLending{fromB2, fromH}},
		} {
			t.Run(version+"/"+caller.name, func(t *testing.T) {
				response := caller.send(t)
				answer := requireDeliveryRankOrder(t, response)
				if !reflect.DeepEqual(answer.StackLending, caller.lending) {
					t.Fatalf("stack_lending %+v, want %+v: %s", answer.StackLending, caller.lending, response.Body.String())
				}
				hidden := []string{other, "acme/other"}
				if !caller.readsH {
					hidden = append(hidden, h, apitest.PrivateTestProject, hiddenTitle, `"lender_pull_request":{"repository":"acme/widgets","number":3}`)
				}
				for _, secret := range hidden {
					if strings.Contains(response.Body.String(), secret) {
						t.Errorf("the order exposes %q: %s", secret, response.Body.String())
					}
				}
			})
		}
		t.Run(version+"/an unread answer holds no stack_lending", func(t *testing.T) {
			response := rig.AsPerson(t, http.MethodPost, path, issues.DeliveryRankOrderRequestForTest{Issues: []string{b1, apitest.MissingIssue}})
			var members map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
				t.Fatal(err)
			}
			if _, unread := members["unread"]; response.Code != http.StatusOK || !unread {
				t.Fatalf("a missing key: %d %s, want 200 and unread", response.Code, response.Body.String())
			}
			if _, set := members["stack_lending"]; set {
				t.Fatalf("the unread answer sets stack_lending: %s", response.Body.String())
			}
		})
	}
}
