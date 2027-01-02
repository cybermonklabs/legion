package main

import (
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
)

func declaredMounts() map[string]bool {
	out := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		out[route.Method+" "+route.Pattern] = true
	}
	return out
}

func TestEachNewAddressIsARouteOfTheServer(t *testing.T) {
	t.Parallel()
	declared := declaredMounts()
	for _, old := range sortedKeys(mixAddresses) {
		if old == mountPattern(rumForward) {
			continue
		}
		if to := mixAddresses[old].To; !declared[to] {
			t.Errorf("the table moves %s to %s, which the server does not declare", old, to)
		}
	}
}

// Each read that the table moves goes to the server at its new address, by the replay's own drawer
// and sender. The server answers it as it answers a read of that address, so it knows each field of
// the query and of the body.
func TestTheServerTakesEachReadAtItsNewAddress(t *testing.T) {
	t.Parallel()
	database, _, rec := seedAsTheFlowDoes(t)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion}
	doc.Source.Complete = true
	doc.Sessions.Day = mixSessionStat{Peak: 4, AnswersPollsPerSecond: 1}
	own := map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1, Callers: 1}}
	for _, old := range sortedKeys(mixAddresses) {
		method, route, _ := strings.Cut(old, " ")
		if method != http.MethodGet {
			continue
		}
		r := mixRoute{Method: method, Route: route, Family: familyOther, Kind: kindRead, RequestsPerDay: mixRefuseAbove, Basis: mixBasisExact,
			CallerKinds: map[string]float64{accesslog.KindSession: 1, mixPersonKind: 1}, AnswerBytes: mixBytes{P50: 200, P95: 2000}}
		r.Peers.Credentials = own
		for _, hole := range routeHoles(route) {
			if resolver, _ := holeResolver(route, hole); resolver == resolveUUID {
				r.Keys = append(r.Keys, mixKeySpread{Hole: hole, Top: []mixKeyWeight{{Key: "00000000-0000-4000-8000-000000000001", Weight: 1}}, Distinct: 1})
			}
		}
		doc.Routes = append(doc.Routes, r)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mix.json")
	writeTestFile(t, path, b)
	s, minted, err := prepareMixDay(t, database, rec, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.edits.close)
	served := declaredMounts()
	for old := range mixAddresses {
		delete(served, old)
	}
	s.moveAddresses(newRouteSet(sortedKeys(served)...))
	keeper, base := serveTheCopysDispatch(t, database, s, minted, func(*dispatchroutes.AppContextOptions) {})
	var reads []*sentRead
	for _, e := range s.entries {
		for i, form := range readForms(e) {
			one := *s
			one.entries = []*mixEntry{form}
			req, held := newMixDrawer(&one, one.sessionIDs(), 7159, nil).draw(rand.New(rand.NewPCG(7159, uint64(i))))
			if !held {
				t.Errorf("%s: the replay drew no request for a caller of the kind %s", e.Name, form.kinds[0])
				continue
			}
			reads = append(reads, &sentRead{entry: e, mount: mountPattern(req.sentRoute()), caller: form.kinds[0], req: req})
		}
	}
	mr := newMixRun(s, newLogger("test", io.Discard))
	keeper.sendAll(base, reads, func(ctx context.Context, a *api, req mixRequest) {
		mr.send(ctx, a, req, true, &requestLoad{recs: newCollector[reqRec](1)})
	})
	moved := map[string]bool{}
	for _, read := range reads {
		if read.mount == read.entry.Name {
			t.Errorf("%s was not moved", read.entry.Name)
		}
		moved[read.entry.Name] = true
		want := http.StatusOK
		if refused, listed := refusedPairs[read.mount+" as "+read.caller]; listed {
			want = refused.status
		}
		if read.got.status != want {
			t.Errorf("%s as %s, sent as %s %s, was answered %d, want %d: %.300q", read.entry.Name, read.caller, read.req.method, read.req.path, read.got.status, want, read.got.text)
		}
	}
	for _, old := range []string{"GET /api/v1/ci-reconcile/passes", "GET /api/v1/issues/{key}/legion", "GET /api/v1/me/asks/waiting-count",
		"GET /api/v1/projects/{key}/related", "GET /api/v1/schema/blocks", "GET /api/v1/search/coverage"} {
		if !moved[old] {
			t.Errorf("the test sent no read of %s: it is left out, since %q", old, leftOutWhy(s, old))
		}
	}
}
