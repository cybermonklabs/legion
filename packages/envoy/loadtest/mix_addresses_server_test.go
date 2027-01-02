package main

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
)

var routesOfALaterServer = []string{"GET /api/v2/people"}

func declaredMounts() map[string]bool {
	out := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		out[route.Method+" "+route.Pattern] = true
	}
	return out
}

func serverWithoutTheOldAddresses() routeSet {
	kept := slices.DeleteFunc(sortedKeys(declaredMounts()), func(mount string) bool {
		return strings.Contains(mount, " /api/v1") && len(mixAddresses[mount]) > 0
	})
	return newRouteSet(append(kept, routesOfALaterServer...)...)
}

func TestEachNewAddressIsARouteOfTheServer(t *testing.T) {
	t.Parallel()
	declared := newRouteSet(sortedKeys(declaredMounts())...)
	for _, old := range sortedKeys(mixAddresses) {
		if old == mountPattern(rumForward) {
			continue
		}
		for _, row := range mixAddresses[old] {
			for _, address := range []string{row.To, row.Find} {
				at := mountOf(address)
				if address != "" && !declared.has(at.Method, at.Pattern) && !slices.Contains(routesOfALaterServer, mountPattern(at)) {
					t.Errorf("the table moves %s to %s, which the server does not declare", old, mountPattern(at))
				}
			}
		}
	}
}

func drawnOldReads(t *testing.T, s *mixSetup) []*sentRead {
	t.Helper()
	var out []*sentRead
	for _, e := range s.entries {
		if e.Method != http.MethodGet || !strings.HasPrefix(e.Route, "/api/v1") || len(mixAddresses[e.Method+" "+e.Route]) == 0 {
			continue
		}
		for i, form := range readForms(e) {
			one := *s
			one.entries = []*mixEntry{form}
			if req, held := newMixDrawer(&one, one.sessionIDs(), 7159, nil).draw(rand.New(rand.NewPCG(7159, uint64(i)))); held {
				out = append(out, &sentRead{entry: e, mount: mountPattern(req.sentRoute()), caller: form.kinds[0], req: req})
			}
		}
	}
	return out
}

// The server has the old addresses and the new ones, so its answer to the old request is the
// measure of the new one. A query that the new address does not know is answered 400 there.
func TestTheServerTakesEachReadAtItsNewAddress(t *testing.T) {
	t.Parallel()
	database, _, rec := seedAsTheFlowDoes(t)
	s, minted, err := prepareMixDay(t, database, rec, everyReadMix(t, database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.edits.close)
	drawOnlyDocumentsThatTheSeedHolds(s)
	const embedKey = "read-test-key"
	endpoint, embedClient, _ := serveStubEmbed(t, stubEmbedOptions{key: embedKey})
	keeper, base := serveTheCopysDispatch(t, database, s, minted, func(o *dispatchroutes.AppContextOptions) {
		o.Embedder = azureClientFor(t, endpoint, embedKey, embedClient)
		o.MeaningVectorArms = true
	})
	send := func(mr *mixRun) func(context.Context, *api, mixRequest) {
		return func(ctx context.Context, a *api, req mixRequest) {
			mr.send(ctx, a, req, true, &requestLoad{recs: newCollector[reqRec](1)})
		}
	}
	old := drawnOldReads(t, s)
	keeper.sendAll(base, old, send(newMixRun(s, newLogger("test", io.Discard))))

	s.moveAddresses(serverWithoutTheOldAddresses())
	moved := drawnOldReads(t, s)
	if len(moved) != len(old) {
		t.Fatalf("the replay draws %d reads for the new addresses, want the %d of the old ones", len(moved), len(old))
	}
	mr := newMixRun(s, newLogger("test", io.Discard))
	finder := newAPI(base, mixAgentToken, 1)
	finder.client.Transport = namedSender{finder.client.Transport, 0}
	declared, answered := newRouteSet(sortedKeys(declaredMounts())...), map[string]bool{}
	var was, now []*sentRead
	for i, read := range moved {
		if at := mountOf(read.mount); !declared.has(at.Method, at.Pattern) {
			continue
		}
		if read.req.find != nil {
			found := false
			got := keeper.answerTo(0, func(ctx context.Context) { found = mr.findItem(ctx, finder, &read.req, true) })
			if !found {
				if old[i].got.status == http.StatusOK {
					t.Errorf("%s as %s was answered 200 at its old address, and GET %s gave no item (%d): %.300q", read.entry.Name, read.caller, read.req.find.path, got.status, got.text)
				}
				continue
			}
			read.req.find = nil
		}
		was, now = append(was, old[i]), append(now, read)
	}
	keeper.sendAll(base, now, send(mr))
	for i, read := range now {
		if strings.Contains(read.mount, " /api/v1") {
			t.Errorf("%s was sent to %s", read.entry.Name, read.mount)
		}
		if want := was[i].got.status; read.got.status != want {
			t.Errorf("%s as %s was answered %d at GET %s and %d at GET %s: %.300q", read.entry.Name, read.caller, want, was[i].req.path, read.got.status, read.req.path, read.got.text)
		}
		answered[read.entry.Name] = answered[read.entry.Name] || read.got.status == http.StatusOK
	}
	for _, m := range mr.movedAddresses() {
		if m.MoreFailed > 0 {
			t.Errorf("%d of the lookups and further pages of %s failed at %s", m.MoreFailed, m.From, m.To)
		}
	}
	for _, name := range []string{addressTestIssueRead, addressTestLegion, addressTestRelated, "GET /api/v1/issues/{key}/comments", "GET /api/v1/issues/{key}/references",
		"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "GET /api/v1/asks/open", "GET /api/v1/references", "GET /api/v1/search"} {
		if !answered[name] {
			t.Errorf("no read of %s was answered 200 at its new address", name)
		}
	}
}

// A write lands at its new address when its item changed: the server could answer 200 to a body
// whose fields it does not know.
func TestTheServerTakesEachWriteAtItsNewAddress(t *testing.T) {
	t.Parallel()
	withDaemon := func(t *testing.T) targetCopy {
		c := writeDaemonCopy(t)
		c.ask(t, 1)
		return c
	}
	const (
		session = accesslog.KindSession
		events  = `select count(*)::text || left($1::text, 0) from events`
		reviews = `select count(*)::text from artifact_reviews where artifact_id = $1::uuid`
		mark    = `select coalesce(max(read_through)::text, '') from user_threads where thread_id = $1::uuid`
	)
	for _, w := range []struct {
		mount, caller, state string
		copy                 func(t *testing.T) targetCopy
	}{
		{answerAskMount, mixPersonKind, writeMoreStates[resolveAskMount], writeTargetCopy},
		{resolveAskMount, session, writeMoreStates[resolveAskMount], withDaemon},
		{editAskMount, session, writeMoreStates[editAskMount], withDaemon},
		{claimMount, session, writeMoreStates[releaseMount], writeTargetCopy},
		{releaseMount, session, writeMoreStates[releaseMount], withDaemon},
		{attestationMount, session, writeMoreStates[attestationMount], withDaemon},
		{editCommentMount, session, `select body from comments where id = $1::uuid`, writeTargetCopy},
		{retractResultMount, session, `select count(*)::text from check_result_retractions where result_id = $1::uuid`, writeTargetCopy},
		{"POST /api/v1/artifacts/{id}/plan-reviews", session, reviews, writeTargetCopy},
		{"POST /api/v1/artifacts/{id}/approval-requests", session, `select count(*)::text from asks where kind = 'approval' and approval->>'artifact_id' = $1`, writeTargetCopy},
		{"POST /api/v1/artifacts/{id}/edits", session, `select max(number)::text from artifact_versions where artifact_id = $1::uuid`, writeTargetCopy},
		{"PUT /api/v1/me/documents/{id}/read", mixPersonKind, `select coalesce(max(version)::text, '') from user_document_reads where artifact_id = $1::uuid`, writeTargetCopy},
		{"PUT /api/v1/me/threads/{id}/read", mixPersonKind, mark, writeTargetCopy},
		{"POST /api/v1/me/inbox/dismiss", mixPersonKind, `select count(*)::text || left($1::text, 0) from user_threads where dismissed_at is not null`, writeTargetCopy},
		{"PUT /api/v1/issues/{key}/design-gates", session, `select count(*)::text from design_gate_changes where issue = $1`, writeTargetCopy},
		{"PUT /api/v1/issues/{key}/role-holders", session, events, writeTargetCopy},
		{"PUT /api/v1/issues/{key}/plans/{id}", session, events, withDaemon},
		{"PUT /api/v1/issues/{key}/steps/{id}", session, events, withDaemon},
		{"PATCH /api/v1/issues/{key}", session, events, writeTargetCopy},
		{"POST /api/v1/issues/{key}/comments", session, events, writeTargetCopy},
		{"POST /api/v1/issues/{key}/asks", session, events, writeTargetCopy},
	} {
		t.Run(w.mount, func(t *testing.T) {
			t.Parallel()
			c := w.copy(t)
			method, route, _ := strings.Cut(w.mount, " ")
			mr, d := c.drawer(t, method, route, w.caller, landing)
			mr.setup.moveAddresses(serverWithoutTheOldAddresses())
			req, held := d.draw(rand.New(rand.NewPCG(3, 9)))
			if !held {
				t.Fatal("the replay drew no item")
			}
			if to := mixAddresses[w.mount][0].mount(); req.sentRoute() != to {
				t.Fatalf("the write goes to %s, want %s", mountPattern(req.sentRoute()), mountPattern(to))
			}
			id := pathID(route, req.drawnPath())
			before := c.value(t, w.state, id)
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("%s as %s was answered %d, want 2xx", wireText(t, req), cmpWho(req), status)
			}
			if after := c.value(t, w.state, id); after == before {
				t.Errorf("%s as %s left %q, want the write to change it", wireText(t, req), cmpWho(req), after)
			}
		})
	}
}
