//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	issueswire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
)

func TestDeliveryRankOrderExplainsLinkRemovalAndDoneReopening(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": otherTestProject, "name": "Other"}); created.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", created.Code, created.Body.String())
			}
			n := rig.Issue(t, otherTestProject, "N", nil)
			u := rig.Issue(t, otherTestProject, "U", nil)
			m := rig.Issue(t, apitest.BrokerTestProject, "M", map[string]any{"blocked_by": []string{n}})
			h := rig.Issue(t, apitest.BrokerTestProject, "H", map[string]any{"blocked_by": []string{m}})
			for key, rank := range map[string]string{h: "a", u: "m", m: "x", n: "z"} {
				apitest.SetBoardRank(t, rig.Database, key, rank)
			}
			request := issues.DeliveryRankOrderRequestForTest{Issues: []string{n, u, m, h}}
			path := "/api/" + version + "/delivery-rank"
			read := func(want []deliveryrank.OrderEntry) {
				t.Helper()
				before := rig.Written(t, request.Issues...)
				answer := requireDeliveryRankOrder(t, rig.Send(t, apitest.ScopedToken, http.MethodPost, path, request))
				if !reflect.DeepEqual(answer.Order, want) {
					t.Fatalf("order = %+v, want %+v", answer.Order, want)
				}
				if after := rig.Written(t, request.Issues...); after != before {
					t.Fatalf("rank read wrote data: before %s; after %s", before, after)
				}
			}
			patch := func(fields map[string]any) {
				t.Helper()
				response := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+m, fields)
				if response.Code != http.StatusOK {
					t.Fatalf("patch M: %d %s", response.Code, response.Body.String())
				}
			}
			inherited := wantRankOrder(
				deliveryrank.OrderEntry{Issue: h},
				deliveryrank.OrderEntry{Issue: m, Inherits: true, RankSource: h,
					RankChain: []deliveryrank.RankLink{{Issue: h, BlockedBy: m}}, RankInputs: []string{h}},
				deliveryrank.OrderEntry{Issue: n, Inherits: true, RankSource: h,
					RankChain: []deliveryrank.RankLink{{Issue: h, BlockedBy: m}, {Issue: m, BlockedBy: n}}, RankInputs: []string{h, m}},
				deliveryrank.OrderEntry{Issue: u},
			)
			read(inherited)
			patch(map[string]any{"blocked_by": []string{}})
			read(wantRankOrder(inherited[0], inherited[1], deliveryrank.OrderEntry{Issue: u}, deliveryrank.OrderEntry{Issue: n}))
			patch(map[string]any{"blocked_by": []string{n}})
			read(inherited)
			patch(map[string]any{"status": "done"})
			read(wantRankOrder(deliveryrank.OrderEntry{Issue: h}, deliveryrank.OrderEntry{Issue: u}, deliveryrank.OrderEntry{Issue: m},
				deliveryrank.OrderEntry{Issue: n, DoneBoundary: []string{m}}))
			patch(map[string]any{"status": "todo"})
			read(inherited)
		})
	}
}

func TestDeliveryRankOrderHidesPrivateDoneBoundaries(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			n := rig.Issue(t, apitest.BrokerTestProject, "Readable prerequisite", nil)
			path := "/api/" + version + "/delivery-rank"
			request := issues.DeliveryRankOrderRequestForTest{Issues: []string{n}}
			body := func() map[string]any {
				t.Helper()
				response := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, request)
				requireDeliveryRankOrder(t, response)
				var out map[string]any
				if err := json.Unmarshal(response.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				delete(out, "read_at")
				return out
			}
			absent := body()
			q := rig.Issue(t, apitest.PrivateTestProject, "Private done boundary", map[string]any{"blocked_by": []string{n}})
			behind := rig.Issue(t, apitest.PrivateTestProject, "Behind the private done boundary", map[string]any{"blocked_by": []string{q}})
			for _, key := range []string{q, behind} {
				response := rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"})
				if response.Code != http.StatusOK {
					t.Fatalf("close %s: %d %s", key, response.Code, response.Body.String())
				}
			}
			rig.MakePrivate(t)
			if hidden := body(); !reflect.DeepEqual(hidden, absent) {
				t.Fatalf("hidden boundary changed the answer: %+v, want absent %+v", hidden, absent)
			}
			want := wantRankOrder(deliveryrank.OrderEntry{Issue: n, DoneBoundary: []string{q}})
			for name, response := range map[string]*httptest.ResponseRecorder{
				"authorized token": rig.Send(t, apitest.NamingToken, http.MethodPost, path, request),
				"person":           rig.AsPerson(t, http.MethodPost, path, request),
			} {
				if got := requireDeliveryRankOrder(t, response); !reflect.DeepEqual(got.Order, want) {
					t.Fatalf("%s: order = %+v, want %+v", name, got.Order, want)
				}
			}
			unread := func(key string) issueswire.RankUnread {
				t.Helper()
				response := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, issues.DeliveryRankOrderRequestForTest{Issues: []string{key}})
				if response.Code != http.StatusOK {
					t.Fatalf("unread: %d %s", response.Code, response.Body.String())
				}
				return apitest.DecodeStrict[issues.DeliveryRankOrderUnreadForTest](t, response).Unread
			}
			if hidden, missing := unread(q), unread(apitest.MissingIssue); hidden.Code != deliveryrank.RankInputMissing || !reflect.DeepEqual(hidden, missing) {
				t.Fatalf("private done key = %+v, missing = %+v", hidden, missing)
			}
			apitest.SeedExec(t, rig.Database, "current public visibility", `update projects set visibility = 'public' where key = $1`, apitest.PrivateTestProject)
			if got := requireDeliveryRankOrder(t, rig.Send(t, apitest.ScopedToken, http.MethodPost, path, request)); !reflect.DeepEqual(got.Order, want) {
				t.Fatalf("public boundary = %+v, want %+v", got.Order, want)
			}
			apitest.SeedExec(t, rig.Database, "current private visibility", `update projects set visibility = 'private' where key = $1`, apitest.PrivateTestProject)
			if hidden := body(); !reflect.DeepEqual(hidden, absent) {
				t.Fatalf("private boundary remained visible: %+v, want %+v", hidden, absent)
			}
		})
	}
}
