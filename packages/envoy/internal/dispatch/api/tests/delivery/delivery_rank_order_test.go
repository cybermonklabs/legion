//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveIssues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
)

const otherTestProject = "OTH"

func TestDeliveryRankOrderRanksIssuesOfAnyProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": otherTestProject, "name": "Other"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", otherTestProject, created.Code, created.Body.String())
	}
	a, b := apitest.BrokerTestProject, otherTestProject
	a1 := rig.Issue(t, a, "a1", nil)
	b1 := rig.Issue(t, b, "b1", nil)
	b2 := rig.Issue(t, b, "b2", nil)
	a2 := rig.Issue(t, a, "a2", nil)
	b3 := rig.Issue(t, b, "b3", nil)
	x3 := rig.Issue(t, a, "Three links down", nil)
	x2 := rig.Issue(t, b, "Two links down", map[string]any{"blocked_by": []string{x3}})
	x1 := rig.Issue(t, a, "One link down", map[string]any{"blocked_by": []string{x2}})
	top := rig.Issue(t, b, "Top of the board", map[string]any{"blocked_by": []string{x1}})
	nonWinning := rig.Issue(t, a, "Non-winning dependent", map[string]any{"blocked_by": []string{x2}})
	foot := rig.Issue(t, b, "Beyond the done link end", nil)
	mid := rig.Issue(t, a, "Done link end", map[string]any{"blocked_by": []string{foot}})
	broken := rig.Issue(t, b, "Top of a broken chain", map[string]any{"blocked_by": []string{mid}})
	for issue, rank := range map[string]string{
		top: "a", broken: "b", b1: "f", a1: "m", a2: "q", b3: "q", b2: "t", foot: "w", x1: "x", x2: "y", x3: "z", nonWinning: "zz",
	} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	apitest.SeedExec(t, rig.Database, "creation times", `update issues set created_at = case key when $1 then '2026-01-02T00:00:00Z'::timestamptz else '2026-01-01T00:00:00Z'::timestamptz end
		where key = any($2)`, a2, []string{a2, b3})
	apitest.SeedExec(t, rig.Database, "a done link end", `update issues set status = 'done', closed_at = now() where key = $1`, mid)
	var eventCount int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, tc := range []struct {
			name   string
			issues []string
			want   []deliveryrank.OrderEntry
		}{
			{"one order across projects", []string{b2, a1, b1}, []deliveryrank.OrderEntry{{Issue: b1}, {Issue: a1}, {Issue: b2}}},
			{"one board rank string, earlier creation first", []string{a2, b3}, []deliveryrank.OrderEntry{{Issue: b3}, {Issue: a2}}},
			{"three links down inherits the top's rank", []string{b1, x3, x2}, []deliveryrank.OrderEntry{
				{Issue: x2, Inherits: true, RankSource: top,
					RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: x1}, {Issue: x1, BlockedBy: x2}}, RankInputs: []string{top, x1, nonWinning}},
				{Issue: x3, Inherits: true, RankSource: top,
					RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: x1}, {Issue: x1, BlockedBy: x2}, {Issue: x2, BlockedBy: x3}}, RankInputs: []string{top, x1, x2, nonWinning}},
				{Issue: b1},
			}},
			{"a done link end breaks inheritance", []string{foot, a1}, []deliveryrank.OrderEntry{{Issue: a1}, {Issue: foot, DoneBoundary: []string{mid}}}},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				tc.want = wantRankOrder(tc.want...)
				call := rig.Caller.Presenting(t, http.MethodPost, "/api/"+version+"/delivery-rank", apitest.ScopedToken, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: tc.issues})
				call.Header.Set("Idempotency-Key", "order-"+version+"-"+tc.name)
				answer := requireDeliveryRankOrder(t, rig.Serve(call))
				if !reflect.DeepEqual(answer.Order, tc.want) {
					t.Fatalf("order %+v, want %+v", answer.Order, tc.want)
				}
			})
		}
	}
	var afterEvents, requestKeys int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from events), (select count(*) from request_keys)`).Scan(&afterEvents, &requestKeys); err != nil {
		t.Fatal(err)
	}
	if afterEvents != eventCount || requestKeys != 0 {
		t.Fatalf("the order changed the event count from %d to %d or stored request keys (%d)", eventCount, afterEvents, requestKeys)
	}
}

func TestDeliveryRankOrderAnswersAnUnreadableIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "A visible issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	apitest.SetBoardRank(t, rig.Database, hidden, "a")
	apitest.SetBoardRank(t, rig.Database, visible, "b")
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		unreadOf := func(issue string) (*httptest.ResponseRecorder, map[string]any) {
			t.Helper()
			response := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{visible, issue}})
			out := apitest.DecodeStrict[apiMoveIssues.DeliveryRankOrderUnreadForTest](t, response)
			if response.Code != http.StatusOK || out.Unread.Code != deliveryrank.RankInputMissing || out.Unread.Reason == "" || out.ReadAt.IsZero() {
				t.Fatalf("%s for %s: %d %s, want 200 and unread %s", version, issue, response.Code, response.Body.String(), deliveryrank.RankInputMissing)
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			delete(body, "read_at")
			return response, body
		}
		private, privateBody := unreadOf(hidden)
		missing, missingBody := unreadOf(apitest.MissingIssue)
		if !reflect.DeepEqual(privateBody, missingBody) || private.Header().Get("Content-Type") != missing.Header().Get("Content-Type") {
			t.Fatalf("%s: the private issue answers %s, and a missing one %s, want one answer", version, private.Body.String(), missing.Body.String())
		}
		for _, named := range []string{hidden, apitest.PrivateTestProject, apitest.MissingIssue} {
			if strings.Contains(private.Body.String(), named) || strings.Contains(missing.Body.String(), named) {
				t.Fatalf("%s: a refusal names %s: %s / %s", version, named, private.Body.String(), missing.Body.String())
			}
		}
		want := wantRankOrder(deliveryrank.OrderEntry{Issue: hidden}, deliveryrank.OrderEntry{Issue: visible})
		for name, response := range map[string]*httptest.ResponseRecorder{
			"the token that names the private project": rig.Send(t, apitest.NamingToken, http.MethodPost, path, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{visible, hidden}}),
			"the person": rig.AsPerson(t, http.MethodPost, path, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{visible, hidden}}),
		} {
			if answer := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(answer.Order, want) {
				t.Fatalf("%s, %s: order %+v, want %+v", version, name, answer.Order, want)
			}
		}
	}
}

func TestDeliveryRankOrderReadsNoIssueTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	b1 := rig.Issue(t, apitest.BrokerTestProject, "b1", nil)
	a1 := rig.Issue(t, apitest.BrokerTestProject, "a1", nil)
	b2 := rig.Issue(t, apitest.BrokerTestProject, "b2", nil)
	foot := rig.Issue(t, apitest.BrokerTestProject, "Foot of a chain through a private issue", nil)
	const title, middle = "Hidden dependent lending its rank", "Hidden middle of a chain"
	hidden := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"blocked_by": []string{b2}})
	mid := rig.Issue(t, apitest.PrivateTestProject, middle, map[string]any{"blocked_by": []string{foot}})
	top := rig.Issue(t, apitest.BrokerTestProject, "Top of a chain through a private issue", map[string]any{"blocked_by": []string{mid}})
	for issue, rank := range map[string]string{hidden: "a", top: "b", b1: "f", a1: "m", mid: "n", b2: "t", foot: "w"} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "hidden sequences", `update issues set last_seq = 800006123 where key = any($1)`, []string{hidden, mid})
	apitest.SeedExec(t, rig.Database, "hidden project sequence", `update projects set last_seq = 800007123 where key = $1`, apitest.PrivateTestProject)
	request := apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{a1, b1, foot, b2}}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		response := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, request)
		answer := requireDeliveryRankOrder(t, response)
		if want := wantRankOrder(deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1}, deliveryrank.OrderEntry{Issue: b2}, deliveryrank.OrderEntry{Issue: foot}); !reflect.DeepEqual(answer.Order, want) {
			t.Fatalf("%s: order %+v, want %+v, as if no private issue existed", version, answer.Order, want)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
			t.Fatal(err)
		}
		if _, set := members["hidden_inputs"]; set {
			t.Fatalf("%s: the order sets hidden_inputs: %s", version, response.Body.String())
		}
		for _, secret := range []string{hidden, mid, apitest.PrivateTestProject, title, middle, "800006123", "800007123"} {
			if strings.Contains(response.Body.String(), secret) {
				t.Errorf("%s: the order exposes %q: %s", version, secret, response.Body.String())
			}
		}
		want := wantRankOrder(
			deliveryrank.OrderEntry{Issue: b2, Inherits: true, RankSource: hidden,
				RankChain: []deliveryrank.RankLink{{Issue: hidden, BlockedBy: b2}}, RankInputs: []string{hidden}},
			deliveryrank.OrderEntry{Issue: foot, Inherits: true, RankSource: top,
				RankChain: []deliveryrank.RankLink{{Issue: top, BlockedBy: mid}, {Issue: mid, BlockedBy: foot}}, RankInputs: []string{top, mid}},
			deliveryrank.OrderEntry{Issue: b1}, deliveryrank.OrderEntry{Issue: a1},
		)
		for name, response := range map[string]*httptest.ResponseRecorder{
			"the token that names the private project": rig.Send(t, apitest.NamingToken, http.MethodPost, path, request),
			"the person": rig.AsPerson(t, http.MethodPost, path, request),
		} {
			if got := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(got.Order, want) {
				t.Fatalf("%s, %s: order %+v, want %+v", version, name, got.Order, want)
			}
		}
	}
}

func TestDeliveryRankOrderRefusesBadInput(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	rig.MakePrivate(t)
	tooMany := make([]string, deliveryrank.MaxCandidates+1)
	for i := range tooMany {
		tooMany[i] = apitest.BrokerTestProject + "-" + strconv.Itoa(i+1)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/delivery-rank"
		for _, test := range []struct {
			name, body, code string
		}{
			{"malformed JSON", `{"issues":[`, "INVALID_JSON"},
			{"omitted issues", `{}`, "INVALID_BODY"},
			{"null issues", `{"issues":null}`, "INVALID_BODY"},
			{"non-array", `{"issues":{}}`, "INVALID_JSON"},
			{"bad key", `{"issues":["no key"]}`, "INVALID_BODY"},
			{"duplicate key", fmt.Sprintf(`{"issues":[%q,%q]}`, issue, issue), "INVALID_BODY"},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(test.body))
				request.Header.Set("Content-Type", "application/json")
				apitest.AssertRankRouteRefusal(t, rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson)), http.StatusBadRequest, test.code)
			})
		}
		valid := apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{issue}}
		apitest.AssertRankRouteRefusal(t, rig.Serve(apitest.BrokerRequest(t, http.MethodPost, path, valid, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
		apitest.AssertRankRouteRefusal(t, rig.AsPerson(t, http.MethodPost, path, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: tooMany}), http.StatusBadRequest, "CAP_EXCEEDED")
		duplicate := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, apiMoveIssues.DeliveryRankOrderRequestForTest{Issues: []string{hidden, hidden}})
		apitest.AssertRankRouteRefusal(t, duplicate, http.StatusBadRequest, "INVALID_BODY")
		if strings.Contains(duplicate.Body.String(), hidden) {
			t.Fatalf("%s: the duplicate refusal names the private issue: %s", version, duplicate.Body.String())
		}
	}
}

func requireDeliveryRankOrder(t *testing.T, response *httptest.ResponseRecorder) apiMoveIssues.DeliveryRankOrderForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("rank order: %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeStrict[apiMoveIssues.DeliveryRankOrderForTest](t, response)
	if answer.Order == nil || answer.StackLending == nil || answer.ReadAt.IsZero() {
		t.Fatalf("rank order %s, want an order, a stack lending array and a snapshot time", response.Body.String())
	}
	for _, entry := range answer.Order {
		if entry.RankChain == nil || entry.RankInputs == nil || entry.DoneBoundary == nil {
			t.Fatalf("rank order %s has a null or omitted explanation array for %s", response.Body.String(), entry.Issue)
		}
	}
	return answer
}

func wantRankOrder(entries ...deliveryrank.OrderEntry) []deliveryrank.OrderEntry {
	for i := range entries {
		if entries[i].RankChain == nil {
			entries[i].RankChain = []deliveryrank.RankLink{}
		}
		if entries[i].RankInputs == nil {
			entries[i].RankInputs = []string{}
		}
		if entries[i].DoneBoundary == nil {
			entries[i].DoneBoundary = []string{}
		}
		slices.Sort(entries[i].RankInputs)
		slices.Sort(entries[i].DoneBoundary)
	}
	return entries
}
