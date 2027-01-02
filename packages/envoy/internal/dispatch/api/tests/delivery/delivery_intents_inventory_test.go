//go:build testhooks

package delivery_test

import (
	"cmp"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction is the inventory of the writes
// that make a delivery (dispatch://INFRA-7343, R1; plan v9, W1 and W3). Its predicate
// (makesADelivery) selects, of every route the table mounts, each write route whose
// request type declares a member named mentions, target or session_ids, whose path names a
// session's messages, or whose request is a comment's create or edit (a comment's body names
// parties, text.ExtractAt), and the four Retry routes by their patterns. It skips the second address
// of a row, which second_addresses_test.go compares with the public one. Each route it selects is
// a row of this test or an exemption with its reason, and one that is neither fails by name, as
// does a row or an exemption of a route it does not select.
//
// Each row writes through its route on a server whose beforeDeliveryCommit reads, inside the
// write's own transaction and before its commit, the delivery intents that transaction holds and
// the committed ones do not: one per addressee, each with the columns of the plan's W2 and the
// dedupe id of its D2, its event that write's own event (the post's first event for a Retry), and
// the claim its attempt row holds. The row is then written again and rolled back at that seam,
// and none of what the second run held is there after. While each request runs the listener
// stand-in takes no send and no role lookup, and for every row but the broadcast's, whose reads
// of its sessions stay before its transaction (the plan's D3), no call at all.
//
// Three more rows repeat a keyed write - a comment, a message, a broadcast - under its key: the
// repeat answers the first run's answer, commits no intent and no attempt, and calls nothing of
// the listener.
func TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	rig := newInventoryRig(t)
	rows := apitest.JoinRows("deliveryIntentRows", func(row apitest.InventoryRow) string { return row.Name },
		rig.VersionRows("v1"), apitest.RowsFor(&deliveryIntentRowsByModule, rig)...)
	visits := apptest.VisitsOfEntries(t, false, makesADelivery)
	for exempt := range deliveryExemptions {
		visits.AddNamed(exempt)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			rig.Check(t, row)
			for _, route := range row.Routes {
				visits.AddNamed(route)
			}
		})
	}
	for _, keyed := range rig.KeyedRows() {
		t.Run(keyed.Name, func(t *testing.T) { rig.CheckRepeat(t, keyed) })
	}
}

var deliveryExemptions = map[string]string{
	"POST /api/v1/comments/{id}/reply": "a session's reply to a mention: its target names the attempt it answers, " +
		"and it opens no attempt and makes no delivery",
	"POST /api/v1/comments/{id}/direct-replies": "a session's answer to an attempt of a direct post: its target names the attempt " +
		"it answers, and it opens no attempt and makes no delivery",
}

var deliveryRetryRoutes = []string{
	"POST /api/v1/comments/{id}/deliveries",
	"POST /api/v1/messages/{id}/deliveries",
}

var deliveryIntentRowsByModule apitest.ModuleRows[func(rig *testserver.InventoryRig) []apitest.InventoryRow]

func makesADelivery(route core.ApiRouteForTest) bool {
	if route.Method == http.MethodGet || route.AtSecondAddress() {
		return false
	}
	for _, request := range routeRequestTypes(route) {
		if request == reflect.TypeFor[core.CommentInputForTest]() || request == reflect.TypeFor[conversations.EditCommentInputForTest]() ||
			declaresADeliveryMember(request) {
			return true
		}
	}
	return strings.Contains(route.Pattern, "{session_id}") && strings.HasSuffix(route.Pattern, "/messages") ||
		slices.Contains(deliveryRetryRoutes, apptest.RouteName(route))
}

func routeRequestTypes(route core.ApiRouteForTest) []reflect.Type {
	var types []reflect.Type
	switch route.Body.Kind {
	case core.BodyStateUnionForTest, core.BodyKindUnionForTest:
		for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			types = append(types, route.Body.Arms[arm])
		}
	default:
		if request := core.ApiRouteShapeForTest(route).Request; request != nil {
			types = append(types, reflect.TypeOf(request))
		}
	}
	return types
}

func declaresADeliveryMember(request reflect.Type) bool {
	for request.Kind() == reflect.Pointer {
		request = request.Elem()
	}
	if request.Kind() != reflect.Struct {
		return false
	}
	for index := range request.NumField() {
		field := request.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" {
			if declaresADeliveryMember(field.Type) {
				return true
			}
			continue
		}
		if name = cmp.Or(name, field.Name); name == "mentions" || name == "target" || name == "session_ids" {
			return true
		}
	}
	return false
}

func newInventoryRig(t *testing.T) *testserver.InventoryRig {
	t.Helper()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-alpha": {Title: "alpha", Capabilities: steer},
		"s-beta":  {Title: "beta", Capabilities: steer},
	}, map[string]string{"r-alpha": "s-alpha"})
	rig := &testserver.InventoryRig{IntentRig: testserver.NewIntentRig(t, "INV", listener, nil, testserver.TestServerOptions{Register: apptest.RegisterModules})}
	rig.Document = testserver.CreateProjectDocument(t, rig.Handler, "INV", "Inventory notes", "# Inventory notes\n").ID
	rig.Commits = &testserver.DeliveryCommits{Database: rig.Database}
	(*api.ServerBeforeDeliveryCommitForTest(rig.Served)) = rig.Commits.BeforeCommit
	return rig
}
