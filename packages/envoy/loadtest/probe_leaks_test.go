package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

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
// subscribed, PROBEB's window comment refused with 503 owes the socket no frame, so its line is
// unmeasured naming the refusal; both writes answered 2xx leave it measured.
func TestTheProbeSocketLineNeedsPROBEBsWritesToAnswer2xxAfterTheSubscribe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		commentStatus int
		want          string
	}{
		{"the comment refused", http.StatusServiceUnavailable, "answered HTTP 503"},
		{"both writes answered", http.StatusCreated, ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/comments"):
				w.WriteHeader(c.commentStatus)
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
