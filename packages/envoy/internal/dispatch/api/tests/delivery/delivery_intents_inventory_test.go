//go:build testhooks

package delivery_test

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction is the inventory of the writes
// that make a delivery (dispatch://INFRA-7343, R1; plan v9, W1 and W3). Its predicate
// (deliveryWriteRoutes) walks every route the table mounts and selects each write route whose
// request type declares a member named mentions, target or session_ids, whose path names a
// session's messages, or whose request is a comment's create or edit (a comment's body names
// parties, text.ExtractAt), and the four Retry routes by their patterns. Each route it selects is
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
	rows := rig.Rows()
	exempt := map[string]string{
		"POST /api/v1/comments/{id}/reply": "a session's reply to a mention: its target names the attempt it answers, " +
			"and it opens no attempt and makes no delivery",
		"POST /api/v2/comments/{id}/replies": "a session's reply to a mention: its target names the attempt it answers, " +
			"and it opens no attempt and makes no delivery",
		"POST /api/v1/comments/{id}/direct-replies": "a session's answer to an attempt of a direct post: its target names the attempt " +
			"it answers, and it opens no attempt and makes no delivery",
		"POST /api/v2/comments/{id}/direct-replies": "a session's answer to an attempt of a direct post: its target names the attempt " +
			"it answers, and it opens no attempt and makes no delivery",
		"POST /api/v2/issues/{key}/notice-comments": "a daemon's notice comment: mentions is declared only to refuse it, " +
			"and the route escapes every party reference in the body so it opens no attempt and makes no delivery",
	}
	selected := deliveryWriteRoutes()
	covered := map[string][]string{}
	for _, row := range rows {
		for _, route := range row.Routes {
			covered[route] = append(covered[route], row.Name)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(selected)) {
		if _, exempted := exempt[route]; len(covered[route]) == 0 && !exempted {
			t.Errorf("%s makes a delivery (%s) and is neither a row of this test nor an exemption with its reason", route, selected[route])
		}
	}
	for _, route := range slices.Sorted(maps.Keys(covered)) {
		if _, ok := selected[route]; !ok {
			t.Errorf("the rows %q name %s, which the predicate does not select as a write that makes a delivery", covered[route], route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(exempt)) {
		if _, ok := selected[route]; !ok {
			t.Errorf("%s is exempt (%s), and the predicate does not select it", route, exempt[route])
		}
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) { rig.Check(t, row) })
	}
	for _, keyed := range rig.KeyedRows() {
		t.Run(keyed.Name, func(t *testing.T) { rig.CheckRepeat(t, keyed) })
	}
}

var deliveryRetryRoutes = []string{
	"POST /api/v1/comments/{id}/deliveries", "POST /api/v2/comments/{id}/deliveries",
	"POST /api/v1/messages/{id}/deliveries", "POST /api/v2/messages/{id}/deliveries",
}

func deliveryWriteRoutes() map[string]string {
	selected := map[string]string{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		var why []string
		for _, request := range routeRequestTypes(route) {
			if request == reflect.TypeFor[core.CommentInputForTest]() || request == reflect.TypeFor[api.EditCommentInputForTest]() {
				why = append(why, "its request is "+request.Name())
			}
			for _, member := range deliveryMembersOf(request) {
				why = append(why, "its request "+request.Name()+" declares "+member)
			}
		}
		if strings.Contains(route.Pattern, "{session_id}") && strings.HasSuffix(route.Pattern, "/messages") {
			why = append(why, "its path names a session's messages")
		}
		if slices.Contains(deliveryRetryRoutes, name) {
			why = append(why, "it is a Retry")
		}
		if len(why) > 0 {
			selected[name] = strings.Join(why, "; ")
		}
	}
	return selected
}

func routeRequestTypes(route core.ApiRouteForTest) []reflect.Type {
	var requests []any
	switch route.Body.Kind {
	case core.BodyStateUnionForTest, core.BodyKindUnionForTest:
		for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			requests = append(requests, route.Body.Arms[arm])
		}
	default:
		requests = append(requests, core.ApiRouteShapeForTest(route).Request)
	}
	var types []reflect.Type
	for _, request := range requests {
		if request != nil {
			types = append(types, reflect.TypeOf(request))
		}
	}
	return types
}

func deliveryMembersOf(request reflect.Type) []string {
	for request.Kind() == reflect.Pointer {
		request = request.Elem()
	}
	if request.Kind() != reflect.Struct {
		return nil
	}
	var members []string
	for index := range request.NumField() {
		field := request.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if field.Anonymous && name == "" {
			members = append(members, deliveryMembersOf(field.Type)...)
			continue
		}
		if name == "" {
			name = field.Name
		}
		if name == "mentions" || name == "target" || name == "session_ids" {
			members = append(members, name)
		}
	}
	return members
}

func newInventoryRig(t *testing.T) *testserver.InventoryRig {
	t.Helper()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-alpha": {Title: "alpha", Capabilities: steer},
		"s-beta":  {Title: "beta", Capabilities: steer},
	}, map[string]string{"r-alpha": "s-alpha"})
	rig := &testserver.InventoryRig{IntentRig: testserver.NewIntentRig(t, "INV", listener, nil, testserver.TestServerOptions{})}
	rig.Document = testserver.CreateProjectDocument(t, rig.Handler, "INV", "Inventory notes", "# Inventory notes\n").ID
	rig.Commits = &testserver.DeliveryCommits{Database: rig.Database}
	(*api.ServerBeforeDeliveryCommitForTest(rig.Served)) = rig.Commits.BeforeCommit
	return rig
}
