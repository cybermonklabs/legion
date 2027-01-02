package main

import (
	"crypto/sha512"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func (c targetCopy) answerBytes(t *testing.T, path string) int64 {
	t.Helper()
	res := newAPI(c.server.URL, mixAgentToken, 1).send(t.Context(), http.MethodGet, path, who{}, "", nil, "", sendOptions{unread: true})
	if !res.ok() {
		t.Fatalf("GET %s answered %d (%v)", path, res.status, res.err)
	}
	return res.bytes
}

func TestAListIsReadWithTheQueriesWhoseAnswersHaveProductionsSizes(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	for i := range 24 {
		title := sha512.Sum512([]byte{byte(i)})
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice",
			map[string]any{"project": "ED", "title": fmt.Sprintf("%x", title), "parent": "ED-1", "force": true, "spec": "# Spec\n\nThe lane drains.\n"})
	}
	answered := map[string]any{"kind": "session", "id": "ses-answered"}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-3/asks", "", map[string]any{"question": "Is the lane named?", "urgency": "low",
		"options": []map[string]string{{"label": "Yes", "description": "It is"}, {"label": "No", "description": "It is not"}}, "actor": answered})
	ask := c.value(t, `select id::text from asks where issue_key = 'ED-3'`)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", "alice", map[string]any{"expected_edited_at": nil, "selected": []string{"Yes"}})

	c.wantProductionsSizes(t, "GET /api/v1/issues", "/api/v1/issues?project=ED&limit=1&offset=0", "/api/v1/issues?parent=ED-1")
	c.wantProductionsSizes(t, "GET /api/v1/asks/open", "/api/v1/asks/open?author_session=ses-answered", "/api/v1/asks/open?author_session=ses-writer")
	c.wantProductionsSizes(t, "GET /api/v2/projects/{key}/issues", "/api/v2/projects/ED/issues?limit=1&offset=0", "/api/v2/projects/ED/issues?limit=250&offset=0")
}

func (c targetCopy) wantProductionsSizes(t *testing.T, mount, smallPath, largePath string) {
	t.Helper()
	small, large := c.answerBytes(t, smallPath), c.answerBytes(t, largePath)
	if large < answerSizeFactor*small {
		t.Fatalf("UNKNOWN: %s has %d bytes and %s has %d, so a draw between them shows nothing", largePath, large, smallPath, small)
	}
	route := itemsRoute(mount)
	route.Requests, route.Answers = 100, mixItemAnswers{Lines: 100, P50: small, P90: large, P95: large}
	mr, d := c.drawerWith(t, itemsOptions(itemsOf(t, route)), itemsMix(mount),
		copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 27}}})
	if err := d.s.measureSizedReads(t.Context(), newAPI(c.server.URL, mixAgentToken, 1), []string{traceSession}, newLogger("test", io.Discard)); err != nil {
		t.Fatal(err)
	}
	r, bytes := rand.New(rand.NewPCG(3, 17)), map[string]int64{}
	var sizes []int64
	for range 2000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("%s: the replay drew no request", mount)
		}
		if _, asked := bytes[req.path]; !asked {
			if status := c.send(t, mr, req); status != http.StatusOK {
				t.Fatalf("the server answered %s with %d, want 200", req.path, status)
			}
			bytes[req.path] = c.answerBytes(t, req.path)
		}
		sizes = append(sizes, bytes[req.path])
	}
	for share, want := range map[float64]int64{.45: small, .9: large} {
		if got := quantileInt(sizes, share); answerSizeFactor*got < want || got > answerSizeFactor*want {
			t.Errorf("%s: the share %.2f of the answers has at most %d bytes, production's has %d; the queries' answers have %v", mount, share, got, want, slices.Sorted(maps.Values(bytes)))
		}
	}
	row := d.s.sizedDraws[0]
	if row.Queries == 0 || row.Production != (mixSizes{P50: small, P90: large, P95: large}) || row.Smallest > answerSizeFactor*small || answerSizeFactor*row.Largest < large {
		t.Errorf("the run records the draw as %+v; the answers run from %d to %d bytes", row, small, large)
	}
}

func TestAReadWithoutGzipTakesTheQueryWhoseAnswerHasProductionsSizeWithoutIt(t *testing.T) {
	t.Parallel()
	answers := []mixSizedAnswer{{query: "limit=10", bytes: 1000, decoded: 9000}, {query: "limit=100", bytes: 9000, decoded: 81000}}
	for plain, want := range map[bool]string{true: "limit=10", false: "limit=100"} {
		if got := nearestAnswers(answers, 9000, plain); len(got) != 1 || got[0].query != want {
			t.Errorf("for 9,000 bytes as sent, without gzip %t, the draw takes %+v, want %s alone", plain, got, want)
		}
	}
}

func TestAnAgentsReadOfAPersonsOwnHistoryIsOfAPersonWithTheLongest(t *testing.T) {
	t.Parallel()
	const answers, reviews = "GET /api/v1/me/answers", "GET /api/v1/me/reviews"
	c := writeTargetCopy(t)
	c.exec(t, `insert into people (email) values ('alice'), ('aaron') on conflict do nothing`)
	doc := itemsMix(answers, reviews)
	for i := range doc.Routes {
		doc.Routes[i].Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1, Callers: 1}}
	}
	_, d := c.drawerWith(t, itemsOptions(nil), doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}})
	if people := d.s.pools.sized[answers]; !slices.Equal(people, []string{"alice"}) {
		t.Errorf("the people who answered are %q, want alice, whose answer the copy holds", people)
	}
	if people, listed := d.s.pools.sized[reviews]; !listed || len(people) > 0 {
		t.Errorf("the people who reviewed are %q (listed %t), and the copy holds no review", people, listed)
	}

	read, alice := d.s.mountEntry(answers), mixAuthor{session: mixBrokerSession, person: "alice"}
	for credential, want := range map[string][]mixAuthor{accesslog.KindBrokerToken: {{}, alice}, accesslog.KindSharedToken: {{}}} {
		if got := d.s.sizedAuthors(mixRequest{entry: read, credential: credential}); !slices.Equal(got, want) {
			t.Errorf("before the load a read with the %s is asked for %+v, want %+v", credential, got, want)
		}
	}
	d.s.sized = map[string]*mixSizedDraw{read.Name: {read: mixSizedReads[answers], production: mixSizes{P50: 100},
		answers: map[string][]mixSizedAnswer{mountPath(answers) + " " + accesslog.KindBrokerToken: {{query: "limit=200&offset=0", person: "alice", bytes: 100}}}}}
	_, requests := requestsOf(t, d, answers, 200)
	if len(requests) == 0 {
		t.Fatal("the replay drew no read of a person's answers")
	}
	for path, req := range requests {
		if path != mountPath(answers)+"?limit=200&offset=0" || req.author.person != alice.person || !strings.HasPrefix(req.author.session, mixBrokerSession+"_history_1_") {
			t.Errorf("the replay sends %s as %+v, want the query whose answer was measured, from a session of %s", path, req.author, alice.person)
		}
	}
	readers, r := map[string]bool{}, rand.New(rand.NewPCG(3, 17))
	for range 1000 {
		readers[d.s.sizedReader(r, read, "alice").session] = true
	}
	if len(readers) != mixSizedReaders {
		t.Errorf("%d sessions read alice's answers, want %d", len(readers), mixSizedReaders)
	}
}

func TestProductionsSizesRunThroughTheirPoints(t *testing.T) {
	t.Parallel()
	sizes := mixSizes{P50: 1000, P90: 16000, P95: 32000}
	for u, want := range map[float64]float64{0: 500, .5: 1000, .7: 4000, .9: 16000, .95: 32000, 1: 64000} {
		if got := sizes.at(u); math.Abs(got-want) > 1e-6*want {
			t.Errorf("the share %g stands at %g bytes, want %g", u, got, want)
		}
	}
	if got := (mixSizes{P50: 100, P95: 50}).at(.95); got != 100 {
		t.Errorf("with a last point below the median the share .95 stands at %g bytes, want the median's 100", got)
	}
}

func TestTheAgentsReadAnIssuesReferencesInTheFormThatTheirClientSends(t *testing.T) {
	t.Parallel()
	const mount = "GET /api/v1/issues/{key}/references"
	wantPathShares(t, drawnPaths(t, itemsDrawer(t, itemsOf(t, itemsRoute(mount, itemOf(1, 100, "ACME-1"))), 1, mount), 200),
		map[string]float64{"/api/v1/issues/ACME-1/references?versions=latest": 1})
}

func TestTheValuesOfAListRunFromItsLargestToItsSmallest(t *testing.T) {
	t.Parallel()
	var list []string
	for i := range 100 {
		list = append(list, fmt.Sprint(i))
	}
	if got, want := strings.Join(spreadValues(list, 8), " "), "0 1 3 7 33 66 99"; got != want {
		t.Errorf("8 values of 100 are %s, want %s", got, want)
	}
	if got := sizedOffsets(1001, 200, 4); !slices.Equal(got, []int{200, 600, 1000}) {
		t.Errorf("4 pages of 1,001 rows begin after the first at %v, want 200, 600 and 1,000", got)
	}
	if got := sizedOffsets(0, 200, 4); len(got) != 0 {
		t.Errorf("a list with no row has further pages at %v", got)
	}
}
