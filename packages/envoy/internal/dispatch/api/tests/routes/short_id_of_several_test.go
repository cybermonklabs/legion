//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAShortIDThatFitsSeveralAsksIsAnsweredFromOneSnapshot(t *testing.T) {
	t.Parallel()
	const short, none = "a5000003", "5d4a3b2c"
	for _, limited := range []bool{false, true} {
		for _, read := range []string{"/api/v2/asks/", "/api/v1/asks/"} {
			for left, moved := range map[int]int{0: 2, 1: 1, 2: 1} {
				t.Run(read+" limited "+strconv.FormatBool(limited)+", left "+strconv.Itoa(left), func(t *testing.T) {
					t.Parallel()
					hook := &afterStatement{}
					rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
					apitest.SeedSnapshotReader(t, rig.Database)
					if limited {
						apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
						apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
					}
					changing := rig.Issue(t, apitest.PrivateTestProject, "Asked beside the change", nil)
					staying := rig.Issue(t, apitest.BrokerTestProject, "Asked apart from it", nil)
					var ids []string
					for n := range moved + left {
						issue := changing
						if n >= moved {
							issue = staying
						}
						ids = append(ids, apitest.ChosenID(short, n+1))
						apitest.SeedAsk(t, rig.Database, issue, ids[n], "Question "+strconv.Itoa(n)+"?")
					}
					testserver.AwaitBackgroundWrites(t, rig.Served)
					send := func(id string) *httptest.ResponseRecorder {
						return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, read+id, nil, "", ""), apitest.SnapshotReader))
					}
					names := func(answer *httptest.ResponseRecorder, n int) bool {
						return strings.Contains(answer.Body.String(), ids[n]) || strings.Contains(answer.Body.String(), "Question "+strconv.Itoa(n)+"?")
					}
					before := send(short)
					for n := range ids {
						if before.Code != http.StatusConflict || !names(before, n) {
							t.Fatalf("control: %d %s, want 409 with each of %v", before.Code, before.Body, ids)
						}
					}
					changed := false
					hook.arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, "from asks item") }, func(context.Context) {
						apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
						changed = true
					})
					during := send(short)
					if !changed {
						t.Fatal("the request did not look the short id up")
					}
					for n := range ids {
						if want := n >= moved; names(during, n) != want {
							t.Errorf("beside the change the answer names %s: %t, want %t: %s", ids[n], !want, want, during.Body)
						}
					}
					switch left {
					case 0:
						requireRefusedAsMissing(t, "a short id that fits none any more", http.StatusNotFound, during, send(none), short, none)
					case 1:
						if whole := send(ids[moved]); during.Code != http.StatusOK || during.Body.String() != whole.Body.String() {
							t.Errorf("a short id that fits one: %d %s, want 200 %s", during.Code, during.Body, whole.Body)
						}
					default:
						if during.Code != http.StatusConflict {
							t.Errorf("a short id that fits two: %d %s, want 409", during.Code, during.Body)
						}
					}
				})
			}
		}
	}
}
