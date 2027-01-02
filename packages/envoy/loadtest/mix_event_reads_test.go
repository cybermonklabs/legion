package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const issueEventsMount = "GET /api/v1/issues/{key}/events"

var eventTestCopy = copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}

func (c targetCopy) addEvents(t *testing.T, issue string, events, words int) {
	t.Helper()
	c.exec(t, `insert into events (issue_key, seq, type, actor, payload, notify)
		select i.key, newest.seq + g, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('title',
			(select string_agg(md5(newest.seq::text || '-' || g::text || '-' || n::text), ' ') from generate_series(1, $3::int) n)), false
		from issues i cross join lateral (select max(e.seq) as seq from events e where e.issue_key = i.key) newest, generate_series(1, $2::int) g
		where i.key = $1`, issue, events, words)
	c.exec(t, `update issues set last_seq = (select max(e.seq) from events e where e.issue_key = issues.key) where key = $1`, issue)
}

func answeredEvents(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := rec.Body.Bytes()
	if rec.Header().Get("Content-Encoding") == encodingGzip {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body, err = io.ReadAll(zr); err != nil {
			t.Fatal(err)
		}
	}
	type event struct {
		ID int64 `json:"id"`
	}
	var page struct {
		Items []event `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		if err := json.Unmarshal(body, &page.Items); err != nil {
			t.Fatalf("the answer %.200q holds no events: %v", body, err)
		}
	}
	ids := make([]string, len(page.Items))
	for i, e := range page.Items {
		ids[i] = fmt.Sprint(e.ID)
	}
	return strings.Join(ids, ",")
}

func (c targetCopy) sendEventRead(t *testing.T, mr *mixRun, req mixRequest) (rec reqRec, asked, ids string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		c.handler.ServeHTTP(answer, r)
		asked = r.URL.RequestURI()
		if answer.Code == http.StatusOK {
			ids = answeredEvents(t, answer)
		}
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	defer server.Close()
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), newAPI(server.URL, mixAgentToken, 1), req, true, &requestLoad{recs: recs})
	sent := recs.snapshot()
	if len(sent) != 1 || sent[0].status != http.StatusOK {
		t.Fatalf("%s was recorded as %+v, want one answer of 200", asked, sent)
	}
	return sent[0], asked, ids
}

// The control is a cursor that no answer moves (answered), by which the third read gives the events again, or
// one that starts at 0, by which the first read gives the copy's own.
func TestAPollGoesOnFromItsLastAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mount, asks string
		moved       bool
	}{
		"v1":                       {eventLogMount, "/api/v1/events/log?limit=1000&after=", false},
		"v1, at its new address":   {eventLogMount, "/api/v2/events?limit=1000&after=", true},
		"v2, which has no v1 form": {eventLogV2Mount, "/api/v2/events?limit=1000&after=", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := writeTargetCopy(t)
			mr, d := c.drawerWith(t, itemsOptions(nil), itemsMix(tc.mount), eventTestCopy)
			if tc.moved {
				mr.setup.moveAddresses(serverWithoutTheOldAddresses())
			}
			r := rand.New(rand.NewPCG(3, 17))
			poll := func() string {
				req, _ := d.draw(r)
				_, asked, ids := c.sendEventRead(t, mr, req)
				if !strings.HasPrefix(asked, tc.asks) {
					t.Errorf("the poll asked %s, want %s<cursor>", asked, tc.asks)
				}
				return ids
			}
			if got := poll(); got != "" {
				t.Errorf("the first poll read the events %s, which the copy held before the run", got)
			}
			for _, events := range []int{1, 3} {
				newest := c.value(t, `select max(id)::text from events`)
				c.addEvents(t, "ED-1", events, 2)
				want := c.value(t, `select string_agg(id::text, ',' order by id) from events where id > $1::text::bigint`, newest)
				if got := poll(); got != want {
					t.Errorf("after %d new events the poll read %q, want %q", events, got, want)
				}
				if got := poll(); got != "" {
					t.Errorf("the poll after that read %q again", got)
				}
			}
			if got, want := mr.events.counts[tc.mount], (mixEventPollCounts{Polls: 5, Empty: 3}); got != want {
				t.Errorf("the run counts its polls as %+v, want %+v", got, want)
			}
		})
	}
}

// The control is eventPoller giving the session itself, by which each replica has a cursor of its own.
func TestTheReplicasOfASessionShareOneCursor(t *testing.T) {
	t.Parallel()
	s, err := newAgentSessions(agentSessionSpread{Requests: []float64{5, 1}}, 3, "run")
	if err != nil {
		t.Fatal(err)
	}
	s.successors[4] = mixBrokerSession + "_run_1"
	poll := func(kind mixEventPoll) mixRequest {
		return mixRequest{entry: &mixEntry{Method: http.MethodGet, Route: "/api/v2/events"}, path: "/api/v2/events?limit=1000",
			caller: accesslog.KindSession, credential: accesslog.KindBrokerToken, eventPoll: kind}
	}
	poller := func(session string) string {
		return eventPoller(s, poll(eventPollNew), &callerCredential{token: authorBrokerToken("token", session, "")})
	}
	busiest, other := poller(heldAgentSession(0)), poller(heldAgentSession(1))
	for _, session := range []string{heldAgentSession(2), s.successors[4]} {
		if got := poller(session); got != busiest {
			t.Errorf("the replica %s of the busiest session polls from the cursor of %s, want that of %s", session, got, busiest)
		}
	}
	if other == busiest {
		t.Errorf("two of production's sessions share the cursor of %s", busiest)
	}

	cursors := newMixEventCursors(100)
	asks := func(kind mixEventPoll, poller, want string) {
		t.Helper()
		req := poll(kind)
		cursors.ask(&req, poller)
		if _, got, _ := strings.Cut(req.path, "limit=1000&"); got != want {
			t.Errorf("the poll asks %q, want %q", got, want)
		}
	}
	told := func(poller string, id int64) {
		cursors.answered(poll(eventPollNew), poller, callResult{status: http.StatusOK, body: fmt.Appendf(nil, `{"items":[{"id":%d}]}`, id)}, true)
	}
	asks(eventPollNew, busiest, "after=100")
	told(busiest, 105)
	asks(eventPollNew, busiest, "after=105")
	asks(eventPollNew, other, "after=105")
	told(other, 109)
	asks(eventPollNew, busiest, "after=105")
	asks(eventPollNew, busiest, "after=109")
	asks(eventPollEmpty, busiest, "after=109&before=110")
}

// The controls are an empty poll without its before (ask), which reads the run's new events, and a log whose polls
// keep limit=1000 (cut), which read more than twice production's p50, and from further back more than twice its p90.
func TestThePollsOfAnHourHaveItsSizes(t *testing.T) {
	t.Parallel()
	for name, plain := range map[string]float64{"with gzip": 0, "without gzip": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			thePollsOfAnHour(t, plain)
		})
	}
}

func thePollsOfAnHour(t *testing.T, plain float64) {
	t.Helper()
	c := writeTargetCopy(t)
	c.addEvents(t, "ED-1", 3000, 16)
	answers := func(mount string, p50, p90, p95 int64) mixItemsRoute {
		route := itemsRoute(mount)
		route.Requests, route.Plain, route.Answers = 1000, plain, mixItemAnswers{Lines: 1000, P50: p50, P90: p90, P95: p95}
		return route
	}
	items := itemsOf(t, answers(eventLogMount, 8860, 100000, 200000), answers(eventLogV2Mount, 50, 1924, 2935))
	mr, d := c.drawerWith(t, itemsOptions(items), itemsMix(eventLogMount, eventLogV2Mount), eventTestCopy)
	c.addEvents(t, "ED-2", 200, 16)

	r, polls := rand.New(rand.NewPCG(3, 17)), map[string]map[mixEventPoll]int{eventLogMount: {}, eventLogV2Mount: {}}
	sizes, known := []int64{}, map[string]int64{}
	readNothing, readNew := false, false
	for range 8000 {
		req, _ := d.draw(r)
		mount := req.entry.Method + " " + req.entry.Route
		polls[mount][req.eventPoll]++
		if req.eventPoll == eventPollEmpty && !readNothing {
			readNothing = true
			if rec, asked, ids := c.sendEventRead(t, mr, req); ids != "" || rec.answerBytes > mixEmptyPollBytes {
				t.Errorf("the empty poll %s read %d bytes with the events %q", asked, rec.answerBytes, ids)
			}
		}
		if mount != eventLogMount {
			continue
		}
		if req.eventPoll == eventPollNew && !readNew {
			readNew = true
			median := int64(8860)
			if rec, asked, _ := c.sendEventRead(t, mr, req); (comparedSize{Run: &rec.answerBytes, Production: &median}).outside() {
				t.Errorf("the poll %s after 200 new events read %d bytes, and production's median is %d", asked, rec.answerBytes, median)
			}
		}
		size := int64(0)
		if req.eventPoll == eventPollBack {
			if known[req.path] == 0 {
				rec, _, _ := c.sendEventRead(t, mr, req)
				known[req.path] = rec.answerBytes
			}
			size = known[req.path]
		}
		sizes = append(sizes, size)
	}
	for mount, want := range map[string]map[mixEventPoll]float64{
		eventLogMount:   {eventPollNew: 0.85, eventPollBack: 0.15},
		eventLogV2Mount: {eventPollNew: 0.358, eventPollEmpty: 0.642},
	} {
		total := 0
		for _, n := range polls[mount] {
			total += n
		}
		for kind := eventPollNew; kind <= eventPollBack; kind++ {
			if got := float64(polls[mount][kind]) / float64(total); math.Abs(got-want[kind]) > 0.03 {
				t.Errorf("%.3f of the polls of %s are of the kind %d, want %.3f", got, mount, kind, want[kind])
			}
		}
	}
	for quantile, want := range map[float64]int64{0.9: 100000, 0.95: 200000} {
		if got := quantileInt(sizes, quantile); (comparedSize{Run: &got, Production: &want}).outside() {
			t.Errorf("the p%g of the log's reads is %d bytes, and production's %d", 100*quantile, got, want)
		}
	}
	for _, read := range mr.record(nil, nil, nil, mixSocketCounts{}).EventReads {
		switch p := read.Polls; {
		case p == nil || read.Production == nil || read.Place == "" || read.Lacks == "":
			t.Errorf("the run's record does not tell how %s is read: %+v", read.Read, read)
		case read.Read == eventLogMount && (len(p.FurtherBack) != 2 || p.FromBack != int64(len(known)) || p.EmptyShare != 0),
			read.Read == eventLogV2Mount && (len(p.FurtherBack) != 0 || p.Empty != 1 || math.Abs(p.EmptyShare-0.642) > 0.001):
			t.Errorf("the run records the polls of %s as %+v", read.Read, *p)
		}
	}
}

func TestThePageOfAnIssuesEventsIsSizedForTheShareOfItsItem(t *testing.T) {
	t.Parallel()
	route := itemsRoute(issueEventsMount, itemReadPlain(itemOf(4, 5000, "ACME-1"), 4), itemReadPlain(itemOf(4, 900, "ACME-2"), 1), itemOf(4, 7000, "ACME-3"), itemReadPlain(itemOf(4, 7000, "GONE-1"), 0))
	route.Plain = 0.5
	s := itemsDrawer(t, itemsOf(t, route), 1, issueEventsMount).s
	if got, want := s.eventWants(), []mixEventWant{{"ACME-2", 900, 0.25}, {"ACME-1", 5000, 1}, {"ACME-3", 7000, 0.5}}; !slices.Equal(got, want) {
		t.Errorf("the pages are sized for %+v, want %+v", got, want)
	}
	for want, text := range map[mixEventWant]float64{{"ACME-2", 9000, 0}: 90000, {"ACME-1", 9000, 1}: 9000, {"ACME-3", 9000, 0.5}: 28460} {
		if got := want.text(mixGzipFit{factor: 0.1, power: 1}); math.Abs(got-text) > 1 {
			t.Errorf("an answer of %+v is a text of %.0f bytes where gzip sends a tenth, want %.0f", want, got, text)
		}
	}
}

// The control is the one form after=0&limit=200 for each item (modeledQuery without the item's page), which reads
// each issue's first 200 events.
func TestTheReadsOfAnIssuesEventsHaveTheItemsSizes(t *testing.T) {
	t.Parallel()
	want := map[string]int64{"ED-1": 90000, "ED-2": 8000, "ED-3": 60}
	for name, tc := range map[string]struct {
		asks  string
		plain float64
		items map[string]int64
		moved bool
	}{
		"with gzip":                        {"/api/v1/issues/", 0, nil, false},
		"without gzip, at the new address": {"/api/v2/issues/", 1, nil, true},
		"one item with and one without it": {"/api/v1/issues/", 0.5, map[string]int64{"ED-1": 10, "ED-2": 0, "ED-3": 0}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := writeTargetCopy(t)
			for _, issue := range []string{"ED-1", "ED-2"} {
				c.addEvents(t, issue, 300, 4)
				c.addEvents(t, issue, 300, 40)
			}
			var items []mixItem
			for _, issue := range sortedKeys(want) {
				item := itemOf(10, want[issue], issue)
				if plain, counted := tc.items[issue]; counted {
					item = itemReadPlain(item, plain)
				}
				items = append(items, item)
			}
			route := itemsRoute(issueEventsMount, items...)
			route.Plain = tc.plain
			mr, d := c.drawerWith(t, itemsOptions(itemsOf(t, route)), itemsMix(issueEventsMount), eventTestCopy)
			if tc.moved {
				mr.setup.moveAddresses(serverWithoutTheOldAddresses())
			}
			r, read := rand.New(rand.NewPCG(3, 17)), map[string]bool{}
			for range 200 {
				req, _ := d.draw(r)
				if read[req.path] {
					continue
				}
				read[req.path] = true
				rec, asked, ids := c.sendEventRead(t, mr, req)
				path, isAsked := strings.CutPrefix(asked, tc.asks)
				issue, _, _ := strings.Cut(path, "/")
				size := want[issue]
				switch {
				case !isAsked || size == 0:
					t.Errorf("the replay asked %s, want an item under %s", asked, tc.asks)
				case size <= mixEmptyPollBytes:
					if ids != "" {
						t.Errorf("%s read the events %q, and production's answer held none", asked, ids)
					}
				case (comparedSize{Run: &rec.answerBytes, Production: &size}).outside():
					t.Errorf("%s was answered with %d bytes, and production's median is %d", asked, rec.answerBytes, size)
				}
			}
			if len(read) != len(want) {
				t.Errorf("the replay read %d pages, want one of each of the %d issues", len(read), len(want))
			}
			reads := mr.record(nil, nil, nil, mixSocketCounts{}).EventReads
			if len(reads) != 1 || reads[0].Pages == nil || reads[0].Pages.Paged != len(want) || reads[0].Pages.Outside != 0 || reads[0].Place == "" {
				t.Errorf("the run records the reads as %+v, want a page of each item's size", reads)
			}
		})
	}
}
