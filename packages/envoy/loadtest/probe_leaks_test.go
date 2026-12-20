package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAPROBEBItemInACountReadIsALeak: a count read whose answer holds a PROBEB item, with every
// count at its expected value, counts that item as a leak for a reader who does not see PROBEB.
func TestAPROBEBItemInACountReadIsALeak(t *testing.T) {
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
	p := newProbe(probeModeOne, "http://127.0.0.1:0", nil, copyProbe{Nonce: "deadbeef1234"}, t.TempDir(), log.New(io.Discard, "", 0))
	p.rankRead(context.Background(), probeReaderA)
	if res := p.results.get(familySearch); !strings.Contains(res.Unmeasured, "rank check") {
		t.Errorf("the search family with no rank words is %+v, want unmeasured naming the rank check", *res)
	}
}
