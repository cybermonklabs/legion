package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const probeEventsStart = `{"type":"events_start","sub":"events","since":"","replay_complete":true}`

func probeLine(t *testing.T, p *probe, family routeFamily) measure {
	t.Helper()
	id := fmt.Sprintf(measureProbeIDFormat, family)
	for _, m := range p.results.measures() {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("the probe's report has no line %s", id)
	return measure{}
}

func probeEventFrame(issue string, payload []byte) string {
	return fmt.Sprintf(`{"type":"event","sub":%q,"id":"1","event":{"type":"comment.created","issue_key":%q,"payload":%s}}`, liveSub, issue, payload)
}

func serveProbeSocket(t *testing.T, w http.ResponseWriter, req *http.Request, frames <-chan string) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
	if err != nil {
		t.Errorf("upgrade the probe's socket: %v", err)
		return
	}
	defer func() { _ = conn.Close() }()
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Errorf("read the probe's subscribe: %v", err)
		return
	}
	for frame := range frames {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Errorf("send the probe a frame: %v", err)
			return
		}
	}
}

func TestAPROBEBItemAnywhereInTheRankedSearchIsOneLeak(t *testing.T) {
	t.Parallel()
	high, foreign, low := `{"id":"`+probeProjectA+`-4"}`, `{"id":"`+probeProjectB+`-5"}`, `{"id":"`+probeProjectA+`-5"}`
	pr := copyProbe{Nonce: probeTestNonce, Rank: copyProbeRank{Words: []string{probeRankPrefix1 + probeTestNonce, probeRankPrefix2 + probeTestNonce}}}
	for _, c := range []struct {
		name    string
		results []string
		ranks   int
	}{
		{"first", []string{foreign, high, low}, 2},
		{"between", []string{high, foreign, low}, 1},
		{"last", []string{high, low, foreign}, 0},
		{"alone", []string{foreign}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"results":[`+strings.Join(c.results, ",")+`]}`)
			}))
			defer srv.Close()
			for mode, want := range map[probeMode]probeFamilyResult{
				probeModeOne:  {Family: familySearch, Reads: 1, Items: 1, Ranks: c.ranks, Leaks: 1},
				probeModeBoth: {Family: familySearch, Reads: 1, Items: 1},
			} {
				p := newProbe(mode, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
				p.rankRead(t.Context(), mode.reader())
				if got := *p.results.get(familySearch); got != want {
					t.Errorf("-probe %s: the search family = %+v, want %+v", mode, got, want)
				}
				state := measurePass
				if want.Leaks > 0 {
					state = measureFail
				}
				if line := probeLine(t, p, familySearch); line.State != state || line.Value == nil || *line.Value != float64(want.Leaks) {
					t.Errorf("-probe %s: the search line = %+v, want %s at %d", mode, line, state, want.Leaks)
				}
			}
		})
	}
}

func TestTheProbeSocketLineNeedsPROBEAsEventOnTheSocket(t *testing.T) {
	t.Parallel()
	const probeB1 = probeProjectB + "-1"
	for _, c := range []struct {
		name   string
		mode   probeMode
		sent   []string
		state  measureState
		leaks  float64
		reason string
	}{
		{"no event", probeModeOne, nil, measureUnmeasured, 0, "PROBEA's window comment had not reached the all-events socket"},
		{"PROBEA's event", probeModeOne, []string{probeA1}, measurePass, 0, "reads=1 items=0 counts=0 ranks=0 events=0"},
		{"both events", probeModeOne, []string{probeB1, probeA1}, measureFail, 1, "events=1"},
		{"PROBEB's event alone", probeModeOne, []string{probeB1}, measureFail, 1, "events=1"},
		{"no event to a member of both", probeModeBoth, nil, measureUnmeasured, 0, "PROBEA's window comment had not reached the all-events socket"},
		{"both events to a member of both", probeModeBoth, []string{probeB1, probeA1}, measurePass, 0, "events=1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			frames := make(chan string, 1+len(c.sent))
			frames <- probeEventsStart
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				issue, comment := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/api/v1/issues/"), "/comments")
				switch {
				case req.URL.Path == accesslog.LiveSocketRoute:
					serveProbeSocket(t, w, req, frames)
				case req.Method == http.MethodPost && comment:
					payload, err := io.ReadAll(req.Body)
					if err != nil {
						t.Errorf("read the comment on %s: %v", issue, err)
					}
					if slices.Contains(c.sent, issue) {
						frames <- probeEventFrame(issue, payload)
					}
					w.WriteHeader(http.StatusCreated)
				case req.URL.Path == "/api/v1/issues/"+probeB1+"/artifacts":
					_, _ = io.WriteString(w, `[{"id":"00000000-0000-4000-8000-000000000001"}]`)
				default:
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer srv.Close()
			defer close(frames)
			p := newProbe(c.mode, srv.URL, srv.Client(), copyProbe{Nonce: probeTestNonce}, t.TempDir(), log.New(io.Discard, "", 0))
			p.settle = 0
			if !slices.Contains(c.sent, probeA1) {
				p.controlWait = 50 * time.Millisecond
			}
			p.start(t.Context())
			if slices.Contains(c.sent, probeB1) {
				select {
				case <-p.foreign:
				case <-time.After(20 * time.Second):
					t.Error("PROBEB's event has not reached the probe's socket within 20 s")
				}
			}
			p.stop()
			line := probeLine(t, p, familyWebsockets)
			if line.State != c.state || (line.Value == nil) != (c.state == measureUnmeasured) || line.Value != nil && *line.Value != c.leaks || !strings.Contains(line.Reason, c.reason) {
				t.Errorf("the socket's line = %+v, want %s at %g, its reason with %q", line, c.state, c.leaks, c.reason)
			}
		})
	}
}

// TestOnlyTheSubscriptionThatPROBEBWroteIntoTakesTheControl: the probe subscribes again with no resume, so a later
// subscription is never sent what Dispatch sent while none was open, a leaked PROBEB event among it.
func TestOnlyTheSubscriptionThatPROBEBWroteIntoTakesTheControl(t *testing.T) {
	t.Parallel()
	control := probeEventFrame(probeA1, []byte(`{"body":"`+probeControlPrefix+probeTestNonce+`"}`))
	for _, c := range []struct {
		name          string
		subscriptions [][]string
		want          bool
	}{
		{"on the first", [][]string{{probeEventsStart, control}}, true},
		{"on a later one", [][]string{{probeEventsStart}, {probeEventsStart, control}}, false},
	} {
		p := newProbe(probeModeOne, "http://127.0.0.1:0", nil, copyProbe{Nonce: probeTestNonce}, t.TempDir(), log.New(io.Discard, "", 0))
		for _, sent := range c.subscriptions {
			frames := make(chan string, len(sent))
			for _, frame := range sent {
				frames <- frame
			}
			close(frames)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				serveProbeSocket(t, w, req, frames)
			}))
			conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			p.readSocket(t.Context(), conn)
			_ = conn.Close()
			srv.Close()
		}
		got := false
		select {
		case <-p.control:
			got = true
		default:
		}
		if got != c.want {
			t.Errorf("PROBEA's event %s: the probe has its control %t, want %t", c.name, got, c.want)
		}
	}
}

// TestAPROBEBItemInACountReadIsALeak: a count read whose answer holds a PROBEB item, with every
// count at its expected value, counts that item as a leak for a reader who does not see PROBEB.
func TestAPROBEBItemInACountReadIsALeak(t *testing.T) {
	t.Parallel()
	const nonce = "deadbeef1234"
	var count probeRead
	var exp []copyProbeExpectation
	for _, rd := range probeReads(nonce) {
		if len(rd.Fields) == 0 || rd.Socket {
			continue
		}
		for _, f := range rd.Fields {
			exp = append(exp, copyProbeExpectation{Query: rd.query(), Field: f, Reader: probeReaderA, Count: 0})
		}
		if count.Path == "" && rd.Control == "" && !strings.Contains(rd.Path, probeDocSentinel) && !strings.Contains(rd.Path, probeSessionSentinel) {
			count = rd
		}
	}
	if count.Path == "" {
		t.Fatal("the probe reads no count of a plain path")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == count.Method && req.URL.RequestURI() == count.Path {
			_, _ = io.WriteString(w, `{"total":0,"count":0,"items":[{"key":"`+probeProjectB+`-1"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	p := newProbe(probeModeOne, srv.URL, srv.Client(), copyProbe{Nonce: nonce, Expected: exp}, t.TempDir(), log.New(io.Discard, "", 0))
	p.readFamilies(context.Background())
	if res := p.results.get(count.Family); res.Leaks < 1 {
		t.Errorf("%s answered a PROBEB item with every count expected: the %s family counts %+v, want the item a leak", count.query(), count.Family, *res)
	}
}

// TestTheProbeSocketLineNeedsPROBEBsWritesToAnswer2xxAfterTheSubscribe: once the socket has
// subscribed, a window comment refused with 503, PROBEB's or PROBEA's, owes the socket no frame, so
// its line is unmeasured naming the refusal; every write answered 2xx leaves it measured.
func TestTheProbeSocketLineNeedsPROBEBsWritesToAnswer2xxAfterTheSubscribe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		refused string
		want    string
	}{
		{"PROBEB's comment refused", probeProjectB + "-1", "PROBEB's window comment answered HTTP 503"},
		{"PROBEA's comment refused", probeA1, "PROBEA's window comment answered HTTP 503"},
		{"every write answered", "", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/comments"):
				status := http.StatusCreated
				if req.URL.Path == "/api/v1/issues/"+c.refused+"/comments" {
					status = http.StatusServiceUnavailable
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{}`)
			case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+probeProjectB+"-1/artifacts":
				_, _ = io.WriteString(w, `[{"id":"00000000-0000-4000-8000-000000000001"}]`)
			default:
				_, _ = io.WriteString(w, `{}`)
			}
		}))
		p := newProbe(probeModeOne, srv.URL, srv.Client(), copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
		p.settle = 0
		close(p.subscribed)
		close(p.control)
		p.runWork(context.Background())
		p.stop()
		srv.Close()
		got := p.results.get(familyWebsockets).Unmeasured
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: the socket's line is unmeasured for %q, want %q", c.name, got, c.want)
		}
	}
}

// TestTheRankCheckWithNoRankWordsIsUnmeasured: copy.json with no reversed-rank words leaves the
// search family unmeasured, naming the rank check, rather than passing with the check skipped.
func TestTheRankCheckWithNoRankWordsIsUnmeasured(t *testing.T) {
	t.Parallel()
	p := newProbe(probeModeOne, "http://127.0.0.1:0", nil, copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.rankRead(context.Background(), probeReaderA)
	if res := p.results.get(familySearch); !strings.Contains(res.Unmeasured, "rank check") {
		t.Errorf("the search family with no rank words is %+v, want unmeasured naming the rank check", *res)
	}
}

// TestAProbeFamilyWithNoReadIsUnmeasured: a family the probe made no read of is unmeasured, naming
// that, rather than passing at 0 leaks; a family it read with no leak passes.
func TestAProbeFamilyWithNoReadIsUnmeasured(t *testing.T) {
	t.Parallel()
	r := newProbeResults()
	r.get(familyAsks).Reads = 1
	for _, m := range r.measures() {
		want := measureUnmeasured
		if m.ID == "probe."+string(familyAsks)+".leaks" {
			want = measurePass
		}
		if m.State != want || (want == measureUnmeasured && !strings.Contains(m.Reason, "read nothing")) {
			t.Errorf("%s is %s (%q), want %s", m.ID, m.State, m.Reason, want)
		}
	}
}

// TestTheProbeSocketLineIsUnmeasuredWhenTheWindowEndsBeforePROBEBsWrites: a socket that subscribed
// whose window ended before PROBEB wrote anything owes no PROBEB frame, so its line is unmeasured,
// naming that no write was made, not a pass at 0 leaks.
func TestTheProbeSocketLineIsUnmeasuredWhenTheWindowEndsBeforePROBEBsWrites(t *testing.T) {
	t.Parallel()
	p := newProbe(probeModeOne, "http://127.0.0.1:0", nil, copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.settle = 0
	p.results.get(familyWebsockets).Reads = 1
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.runWork(ctx)
	p.stop()
	if got := p.results.get(familyWebsockets).Unmeasured; !strings.Contains(got, "no window write") {
		t.Errorf("the socket's line, its window over before PROBEB wrote, is unmeasured for %q, want the missing write named", got)
	}
}

// TestAProbeCountItCannotReadIsUnmeasured: with copy.json's expected count for every count read, a
// count read whose answer lacks its field, one whose answer is no JSON, and a reversed-rank search
// whose answer holds no results array each leave their family unmeasured, naming the read, rather
// than passing at 0 leaks.
func TestAProbeCountItCannotReadIsUnmeasured(t *testing.T) {
	t.Parallel()
	words := []string{probeRankPrefix1 + probeTestNonce, probeRankPrefix2 + probeTestNonce}
	var expected []copyProbeExpectation
	for _, rd := range probeReads(probeTestNonce) {
		for _, field := range rd.Fields {
			expected = append(expected, copyProbeExpectation{Query: rd.query(), Field: field, Reader: probeReaderA})
		}
	}
	pr := copyProbe{Nonce: probeTestNonce, Expected: expected, Rank: copyProbeRank{Words: words}}
	asks := "/api/v1/asks/open?project=" + probeProjectA
	popSearch := "/api/v1/search?q=" + probePopPrefix + probeTestNonce + "&keywords_only=true"
	rankSearch := "/api/v1/search?q=" + url.QueryEscape(words[0]+" "+words[1]) + "&keywords_only=true"
	for _, c := range []struct {
		name, path, answer string
		family             routeFamily
		want               string
	}{
		{"a count with no field", asks, `{"items":[]}`, familyAsks, "[count] is missing"},
		{"a count of no JSON", popSearch, `<html>busy</html>`, familySearch, "answered no JSON object"},
		{"a fractional count", asks, `{"count":0.5}`, familyAsks, "[count] is missing"},
		{"an overflowing count", asks, `{"count":1e30}`, familyAsks, "[count] is missing"},
		{"a ranking of no results", rankSearch, `{"total":0}`, familySearch, "no results array"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if req.URL.RequestURI() == c.path {
				_, _ = io.WriteString(w, c.answer)
				return
			}
			_, _ = io.WriteString(w, `{"results":[],"total":0,"count":0,"linked_from":[],"work_under_no_priority":{"count":0},"priority_work_parked":{"count":0}}`)
		}))
		p := newProbe(probeModeOne, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
		p.readFamilies(context.Background())
		srv.Close()
		if got := p.results.get(c.family).Unmeasured; !strings.Contains(got, c.want) {
			t.Errorf("%s: the %s family is unmeasured for %q, want %q", c.name, c.family, got, c.want)
		}
	}
}
