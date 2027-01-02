package main

import (
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const referencesTestMount = "GET /api/v1/references"

func referencesMix() mixDocument {
	doc := itemsMix(referencesTestMount, "GET /api/v1/comments/{id}", "GET /api/v1/asks/{id}", "GET /api/v1/issues/{key}/references")
	for i, rate := range []float64{10, 3, 1, 1} {
		r := &doc.Routes[i]
		r.RequestsPerDay *= rate
		r.RequestsPerHour[0] *= rate
		r.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: 1, Callers: 1}}
	}
	return doc
}

func requestsOf(t *testing.T, d *mixDrawer, mount string, n int) (paths []string, requests map[string]mixRequest) {
	t.Helper()
	requests = map[string]mixRequest{}
	r := rand.New(rand.NewPCG(3, 17))
	for range n {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatal("the replay drew no request")
		}
		if req.entry.Method+" "+req.entry.Route == mount {
			paths = append(paths, req.path)
			requests[req.path] = req
		}
	}
	return paths, requests
}

func (c targetCopy) wantReferencesAnswered(t *testing.T, mr *mixRun, requests map[string]mixRequest) {
	t.Helper()
	for _, path := range sortedKeys(requests) {
		if status := c.send(t, mr, requests[path]); status != http.StatusOK {
			t.Errorf("the server answered %s with %d, want 200", path, status)
		}
	}
}

func TestAReadOfReferencesNamesTheItemsThatTheAgentsAreShown(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 2)
	comment := c.value(t, `select id::text from comments where issue_key = 'ED-1' and author->>'kind' = 'session'`)
	ask := c.value(t, `select id::text from asks where issue_key = 'ED-2'`)
	references := itemsRoute(referencesTestMount)
	references.Requests = 40
	items := itemsOf(t, references,
		itemsRoute("GET /api/v1/comments/{id}", itemOf(30, 500, comment), itemOf(10, 900, "10000000-0000-4000-8000-000000000001")),
		itemsRoute("GET /api/v1/asks/{id}", itemOf(5, 700, ask)),
		itemsRoute("GET /api/v1/issues/{key}/references", itemOf(5, 800, "ED-3")))
	mr, d := c.drawerWith(t, itemsOptions(items), referencesMix(), rec)

	want := map[string]float64{}
	for replica := range rec.Multiple {
		for node, share := range map[string]float64{
			d.s.replicaIssue("ED-1", replica) + "/comment/" + copyReplicaID(comment, replica): .6,
			d.s.replicaIssue("ED-2", replica) + "/ask/" + copyReplicaID(ask, replica):         .2,
			d.s.replicaIssue("ED-3", replica):                                                 .2,
		} {
			named := url.QueryEscape("dispatch://" + node)
			to := "to=" + named
			if !strings.Contains(node, "/") {
				to += "&kind=child_of%2Cblocked_by"
			}
			for _, query := range []string{"from=" + named, to} {
				want[mountPath(referencesTestMount)+"?"+query] = share / 2 / float64(rec.Multiple)
			}
		}
	}
	paths, requests := requestsOf(t, d, referencesTestMount, 30000)
	wantPathShares(t, paths, want)
	c.wantReferencesAnswered(t, mr, requests)

	record := routeItemDraw{Method: http.MethodGet, Route: mountPath(referencesTestMount),
		ItemsOf: "GET /api/v1/comments/{id}, GET /api/v1/asks/{id}, GET /api/v1/issues/{key}/references", Items: 4, StandInItems: 1, Requests: 40, StandInRequests: 6}
	if got := itemDrawOf(t, d.s, referencesTestMount); got != record {
		t.Errorf("the run records the draw as %+v, want %+v", got, record)
	}
}

func TestWithNoItemsFileAReadOfReferencesNamesAnItemOfTheCopy(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	mr, d := c.drawerWith(t, itemsOptions(nil), referencesMix(), copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}})
	paths, requests := requestsOf(t, d, referencesTestMount, 3000)
	c.wantReferencesAnswered(t, mr, requests)
	sent := map[string]float64{}
	for _, path := range paths {
		_, rawQuery, _ := strings.Cut(path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		kind := "issue"
		if parts := strings.Split(strings.TrimPrefix(query.Get("to")+query.Get("from"), "dispatch://"), "/"); len(parts) > 1 {
			kind = parts[1]
		}
		sent[kind] += 1 / float64(len(paths))
	}
	for kind, want := range map[string]float64{"comment": .6, "ask": .2, "issue": .2} {
		if sent[kind] < want-.05 || sent[kind] > want+.05 {
			t.Errorf("%.3f of the reads name a node of the kind %s, want the share %.1f of the reads that show one", sent[kind], kind, want)
		}
	}
}

func TestAReadOfANodesLinksNamesNoKindsInTheNodeView(t *testing.T) {
	t.Parallel()
	for form, want := range map[string]bool{"view=node": false, mixPlainForm: true} {
		doc := referencesMix()
		doc.Routes[0].ReadForms = &mixReadForms{Forms: []mixFormShare{{Form: form, Share: 1}}}
		s, err := planMixSetup(itemsOptions(nil), doc, "", copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 3}}}, "", dryMixPools(16))
		if err != nil {
			t.Fatal(err)
		}
		paths, _ := requestsOf(t, newMixDrawer(s, []string{traceSession}, 1, nil), referencesTestMount, 3000)
		ofIssues := 0
		for _, path := range paths {
			_, rawQuery, _ := strings.Cut(path, "?")
			query, err := url.ParseQuery(rawQuery)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if to := strings.TrimPrefix(query.Get("to"), "dispatch://"); to == "" || strings.Contains(to, "/") {
				continue
			}
			ofIssues++
			if named := query.Has("kind"); named != want || (query.Get("view") == "node") == want {
				t.Fatalf("in the form %q the replay sends %s, which names kinds: %t, want %t", form, path, named, want)
			}
		}
		if ofIssues == 0 {
			t.Errorf("in the form %q the replay read no issue's links", form)
		}
	}
}
