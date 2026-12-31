//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestGoingMountedRequestsReadFrozenWordsWhereTheServerHoldsThem(t *testing.T) {
	for _, frozen := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored words", true: "frozen words"}[frozen], func(t *testing.T) {
			answerer := &fakeAnswerer{searches: "pelican", frames: []going.Event{going.End(1, 1)}}
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Answerer: answerer, Clock: clocktest.Held(),
			})
			issue, title := testserver.SeedGoingProject(t, handler, "LIVE")
			if frozen {
				served.Deps.TestHooks.FrozenSearch = &core.GoingFrozenSearch{Questions: map[core.GoingFrozenKey]*core.GoingFrozenQuestion{
					{Project: "LIVE", Words: "pelican"}: {Reads: []displaymodel.SearchResponse{{
						Results: []displaymodel.SearchResult{{Kind: "issue", ID: "FROZEN-1", Snippet: "frozen pelican words"}},
					}}},
				}}
			}
			rig := testserver.GoingRoutesRig{Handler: handler, Database: database, Server: testserver.DirectServer(deps)}
			response := rig.Ask(t, "alice", api.CreateGoingRequestInputForTest{Words: "pelican", Project: "LIVE"})
			apitest.RequireTaken(t, "ask through the mounted route", response, http.StatusCreated)
			id := apitest.DecodeBody[apitest.AskedRun](t, response).ID
			rig.AwaitTerminal(t, id)
			_, hits, _ := answerer.Read()
			if frozen {
				if len(hits) != 1 || hits[0].ID != "FROZEN-1" || hits[0].Snippet != "frozen pelican words" {
					t.Fatalf("frozen seed = %+v; want the frozen hit", hits)
				}
				return
			}
			if !slices.ContainsFunc(hits, func(hit going.Hit) bool { return hit.ID == issue && hit.Title == title }) {
				t.Fatalf("the card did not read its stored issue %s: %+v", issue, hits)
			}
		})
	}
}
