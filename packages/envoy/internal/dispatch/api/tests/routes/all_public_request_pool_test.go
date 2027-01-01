//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAllPublicDeploymentUnchanged sends each read that runs on the request pool, as its drive does, to a server without such
// a pool and to one beside it, over one seeded database where every project is public. Both answer the same, with row
// security off and with it on. A read that moves is in it as soon as its declaration sets OnRequestPool.
func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	mux := http.NewServeMux()
	beside := testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)(mux, t.Context(), world.Rig.Deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, beside) })
	drives := maps.Clone(testserver.ReadRowDrives)
	maps.Copy(drives, apitest.GetWriteDrives)
	senders := []apitest.DriveSend{
		world.BrokerSend("the machine login's token", world.Writer),
		testserver.PersonalSend("a person's token", world.PersonalWriter),
	}
	for _, state := range []struct {
		name, role string
		enter      func()
	}{
		{"row security is off", store.OpenRole, func() {}},
		{"row security is on", store.RequestRole, func() { storetest.TurnRowSecurityOn(t, world.Raw) }},
	} {
		state.enter()
		roles.Store(&storetest.RequestRoles{})
		moved := 0
		for _, route := range testserver.ServedRoutes(world.Rig.Served) {
			if !route.OnRequestPool || route.Method != http.MethodGet {
				continue
			}
			moved++
			name := route.Method + " " + route.Pattern
			drive, driven := drives[name]
			if !driven {
				t.Errorf("%s has no drive in ReadRowDrives or GetWriteDrives", name)
				continue
			}
			target := world.Fill(t, drive.Target)
			for _, sender := range senders {
				answers := make([]*httptest.ResponseRecorder, 2)
				for index, handler := range []http.Handler{world.Rig.Handler, mux} {
					answers[index] = httptest.NewRecorder()
					handler.ServeHTTP(answers[index], sender.Request(t, target))
				}
				want, got := answers[0], answers[1]
				if want.Code != max(drive.Status, http.StatusOK) {
					t.Errorf("%s as %s: %d %s", target, sender.Who, want.Code, apitest.CutBody(want.Body.String()))
				}
				if difference := answerDifference(t, got, want, drive.Volatile); difference != "" {
					t.Errorf("while %s, %s as %s, beside a request pool first: %s", state.name, target, sender.Who, difference)
				}
			}
		}
		if moved == 0 {
			t.Fatal("no read runs on the request pool")
		}
		roles.Load().Require(t, "while "+state.name, state.role)
	}
}

func answerDifference(t *testing.T, got, want *httptest.ResponseRecorder, volatile []apitest.VolatileMember) string {
	t.Helper()
	if got.Code == want.Code && got.Body.String() == want.Body.String() {
		return ""
	}
	whole := apitest.CutBody(got.Body.String()) + "\nand\n" + apitest.CutBody(want.Body.String())
	var gotBody, wantBody any
	if got.Code != want.Code || json.Unmarshal(got.Body.Bytes(), &gotBody) != nil || json.Unmarshal(want.Body.Bytes(), &wantBody) != nil || len(volatile) == 0 {
		return whole
	}
	for _, member := range volatile {
		apitest.DropMember(gotBody, strings.Split(member.Path, "."))
		apitest.DropMember(wantBody, strings.Split(member.Path, "."))
	}
	return strings.Join(apitest.MemberDifferences("", gotBody, wantBody, nil), "\n")
}
