//go:build testhooks

package search_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnOpenedHitAnswersTheSameInEachStateOfRowSecurity: beside a request pool, with row security off, with it off and
// dave a limited member of SEEN, and with it on, alice and dave each open a hit of their own search of SEEN, and the
// route stores it. Each is refused a hit of the other's search: as another caller's, and as a missing one where dave,
// limited, may not read alice's record. The database role shows that the route runs its statements as a request, the
// refusals included. At the end, alice's new search is hidden from the role of requests, and her hit of it answers as
// one of a missing search: the route reads the record in that role.
func TestAnOpenedHitAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	const dave = "dave@example.com"
	makers := []string{"alice", dave}
	for _, person := range makers {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	hit, inSeen := map[string]any{"kind": "issue", "id": seen, "rank": 1}, `{"projects":["SEEN"],"project_count":1}`
	searchOf := func(maker string) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: time.Now(), CallerID: maker, Filters: inSeen, Kinds: []string{"issue"}, Ids: []string{seen}}
	}
	limit := func() { testserver.SeedMember(t, database, deps, dave, "restricted", "SEEN") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		records := apitest.SeedSearchRecords(t, database, searchOf(makers[0]), searchOf(makers[1]))
		for index, maker := range makers {
			other, refusal := makers[1-index], apicode.SearchRecordNotYours
			if state.Policies && other == dave {
				refusal = apicode.SearchRecordNotFound
			}
			state.RequireRole(t, openedHitRoute, func() {
				apitest.RequireTaken(t, "while "+state.Name+", "+maker+" opens a hit of their own search",
					openHit(t, handler, records[index], maker, uuid.NewString(), hit), http.StatusCreated)
			})
			state.RequireRole(t, openedHitRoute, func() {
				requireOpenedHitRefused(t, "while "+state.Name+", "+other+" opens a hit of "+maker+"'s search",
					openHit(t, handler, records[index], other, uuid.NewString(), hit), refusal)
			})
			if got := len(openedHitsOf(t, database, records[index])); got != 1 {
				t.Errorf("while %s, %s's search holds %d opened hits, want their own one", state.Name, maker, got)
			}
		}
	})

	hidden := apitest.SeedSearchRecords(t, database, searchOf("alice"))[0]
	storetest.HideFromRequests(t, database, "search_records", "id = '"+hidden+"'")
	requireOpenedHitRefused(t, "alice opens a hit of her search, hidden from the role of requests",
		openHit(t, handler, hidden, "alice", uuid.NewString(), hit), apicode.SearchRecordNotFound)
}
