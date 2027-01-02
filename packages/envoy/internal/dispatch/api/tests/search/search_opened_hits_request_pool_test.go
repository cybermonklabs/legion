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
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnOpenedHitAnswersTheSameInEachStateOfRowSecurity: beside a request pool, while TIDE1 is private to alice, with row
// security off, with it off and dave a limited member of SEEN, and with it on, alice and dave each open a hit of their own
// search of SEEN, and the route stores it. Each is refused a hit of the other's search: as another caller's, and as a
// missing one where dave, limited, may not read alice's record. A service account, which does not see TIDE1, opens a hit of
// its own search, which names no project. carol opens a hit of her search for the key TIDE2, and is answered for her search
// for the key TIDE12 as for a missing one: its letters name TIDE1 too, which she does not see. The database role shows that
// the route runs its statements as a request. At the end, a new search of alice is hidden from the role of requests, and
// she opens a hit of it, since the route reads and locks the record as the tables' owner under the rule that it declares.
// With the issues of SEEN hidden from that role too, the hit is refused as one the record does not hold: the route reads
// the items in the role of requests.
func TestAnOpenedHitAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Oidc:     issuer.Verifier(t),
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	handler, database, deps := rig.Handler, rig.Database, rig.Deps
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	tide := apitest.CreateInteractionIssue(t, handler, "TIDE", "Quaymoor tide gauge", "Notes on the tide gauge.").Key
	apitest.CreateTestProject(t, handler, "TIDE1")
	const dave, carol = "dave@example.com", "carol@example.com"
	makers := []string{"alice", dave}
	for _, person := range []string{"alice", dave, carol} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	service := bearerOf(t, rig, issuer.MintMethod(t, apitest.ServiceTokenAudience))
	serviceSearch, servicePage := searchPageAs(t, rig, service, "/api/v1/search?q=quaymoor")
	if record := oneSearchRecord(t, database, "id = $1::uuid", serviceSearch); record.CallerKind != "service" {
		t.Fatalf("the service account's search is recorded for a caller of kind %s, want service", record.CallerKind)
	}
	serviceHit := map[string]any{"kind": "issue", "id": tide, "rank": rankOnPage(t, servicePage, "issue", tide)}
	testserver.MakeProjectPrivate(t, database, deps, "TIDE1")

	hit, tideHit, inSeen := map[string]any{"kind": "issue", "id": seen, "rank": 1}, map[string]any{"kind": "issue", "id": tide, "rank": 1},
		`{"projects":["SEEN"],"project_count":1}`
	searchOf := func(maker string) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: time.Now(), CallerID: maker, Filters: inSeen, Kinds: []string{"issue"}, Ids: []string{seen}}
	}
	keySearch := func(words, filters string) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: time.Now(), CallerID: carol, Shape: searchkit.SearchShapeIssueKey, Words: words, Filters: filters,
			Kinds: []string{"issue"}, Ids: []string{tide}}
	}
	limit := func() { testserver.SeedMember(t, database, deps, dave, "restricted", "SEEN") }
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		records := apitest.SeedSearchRecords(t, database, searchOf(makers[0]), searchOf(makers[1]),
			keySearch("TIDE2", `{"project_count":1}`), keySearch("TIDE12", `{"project_count":2}`))
		for index, maker := range makers {
			other, refusal := makers[1-index], apicode.SearchRecordNotYours
			if state.Policies && other == dave {
				refusal = apicode.SearchRecordNotFound
			}
			state.RequireRole(t, openedHitRoute, func() {
				apitest.RequireTaken(t, "while "+state.Name+", "+maker+" opens a hit of their own search",
					openHit(t, handler, records[index], maker, uuid.NewString(), hit), http.StatusCreated)
				requireOpenedHitRefused(t, "while "+state.Name+", "+other+" opens a hit of "+maker+"'s search",
					openHit(t, handler, records[index], other, uuid.NewString(), hit), refusal)
			})
			if got := len(openedHitsOf(t, database, records[index])); got != 1 {
				t.Errorf("while %s, %s's search holds %d opened hits, want their own one", state.Name, maker, got)
			}
		}
		state.RequireRole(t, openedHitRoute, func() {
			apitest.RequireTaken(t, "while "+state.Name+", the service account opens a hit of its own search, which names no project",
				service(http.MethodPost, "/api/v2/search-records/"+serviceSearch+"/opened-hits", serviceHit), http.StatusCreated)
			apitest.RequireTaken(t, "while "+state.Name+", carol opens a hit of her search for the key TIDE2",
				openHit(t, handler, records[2], carol, uuid.NewString(), tideHit), http.StatusCreated)
			requireOpenedHitRefused(t, "while "+state.Name+", carol opens a hit of her search for the key TIDE12, whose letters name TIDE1 too",
				openHit(t, handler, records[3], carol, uuid.NewString(), tideHit), apicode.SearchRecordNotFound)
		})
		if got := len(openedHitsOf(t, database, records[3])); got != 0 {
			t.Errorf("while %s, carol's search for the key TIDE12 holds %d opened hits, want none", state.Name, got)
		}
	})

	hidden := apitest.SeedSearchRecords(t, database, searchOf("alice"))[0]
	storetest.HideFromRequests(t, database, "search_records", "id = '"+hidden+"'")
	apitest.RequireTaken(t, "alice opens a hit of her search, hidden from the role of requests",
		openHit(t, handler, hidden, "alice", uuid.NewString(), hit), http.StatusCreated)
	storetest.HideFromRequests(t, database, "issues", "project_key = 'SEEN'")
	requireOpenedHitRefused(t, "alice opens a hit of her search, with the issues of SEEN hidden from the role of requests",
		openHit(t, handler, hidden, "alice", uuid.NewString(), hit), apicode.OpenedHitNotAtRank)
}
