package main

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/testwait"
)

// liveAnswer is what liveServer does with one upgrade: it closes the socket once the page's
// subscription began, refuses the upgrade, or, without either, keeps the socket.
type liveAnswer struct {
	code    int
	reason  string
	refusal int
}

func liveServer(t *testing.T, answers []liveAnswer) string {
	t.Helper()
	var upgrades atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(upgrades.Add(1))
		var answer liveAnswer
		if n <= len(answers) {
			answer = answers[n-1]
		}
		if answer.refusal != 0 {
			w.WriteHeader(answer.refusal)
			return
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`)) != nil {
			return
		}
		if answer.code != 0 {
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(answer.code, answer.reason), time.Now().Add(time.Second))
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	url, err := liveSocketURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return url
}

func openLivePage(t *testing.T, url string, retry time.Duration) *liveSockets {
	t.Helper()
	sockets := &liveSockets{url: url, retry: retry, standing: 1, frame: func(liveFrame) {}, pages: newLivePages()}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	sockets.stand(ctx, &wg)
	t.Cleanup(func() { cancel(); wg.Wait() })
	return sockets
}

func liveBack(t *testing.T, sockets *liveSockets, closes int) []liveClose {
	t.Helper()
	var got liveCloses
	testwait.Eventually(t, "the page to be back after each close", func() bool {
		got = sockets.pages.record(1)
		return len(got.Closes) == closes && !slices.ContainsFunc(got.Closes, func(c liveClose) bool { return c.BackAt == nil })
	})
	return got.Closes
}

func TestALivePageOpensItsNextSocketAtOnceOnlyAfterTheCodeOfAnExpiredLogin(t *testing.T) {
	t.Parallel()
	t.Run("at once", func(t *testing.T) {
		t.Parallel()
		url := liveServer(t, []liveAnswer{{code: 4001, reason: "credential expired"}})
		sockets := openLivePage(t, url, time.Hour)
		c := liveBack(t, sockets, 1)[0]
		if c.Code != 4001 || c.Reason != "credential expired" || c.Asked {
			t.Errorf("the close is noted as %+v", c)
		}
	})
	t.Run("after its delay", func(t *testing.T) {
		t.Parallel()
		const retry = 50 * time.Millisecond
		url := liveServer(t, []liveAnswer{{code: 1013, reason: liveCheckUnanswered}, {refusal: http.StatusTooManyRequests}})
		sockets := openLivePage(t, url, retry)
		c := liveBack(t, sockets, 1)[0]
		if c.Code != 1013 || c.Reason != liveCheckUnanswered || c.Asked || c.BackAt.Sub(c.At) < 2*retry {
			t.Errorf("the close is noted as %+v, back after %s", c, c.BackAt.Sub(c.At))
		}
		if closed := sockets.closeAll(); closed != 1 {
			t.Fatalf("the run closed %d sockets, want 1", closed)
		}
		if c := liveBack(t, sockets, 2)[1]; !c.Asked || c.Code != 0 {
			t.Errorf("the run's own close is noted as %+v", c)
		}
		if got := sockets.pages.record(1); got.Opened != 1 || got.Refused["429"] != 1 || len(got.Refused) != 1 {
			t.Errorf("the run notes %d opened pages and the refused upgrades %v", got.Opened, got.Refused)
		}
	})
}

func liveRunOf(change func(*overloadData)) *overloadData {
	from := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	at := func(after time.Duration) time.Time { return from.Add(after) }
	back := func(after time.Duration) *time.Time { b := at(after); return &b }
	d := &overloadData{
		steps:  []overloadStep{{Name: "steady", From: from, To: at(16 * time.Minute), Factor: 1}},
		stalls: []overloadStall{{Kind: stallDatabase, From: at(9 * time.Minute), To: at(10*time.Minute + 30*time.Second)}},
		pools: []poolReading{
			{At: at(time.Minute), Pools: []string{"live", "requests"}, LiveWaitMs: 25},
			{At: at(9*time.Minute + 20*time.Second), LiveWaitMs: 3000},
			{At: at(12 * time.Minute), Pools: []string{"live", "requests"}, LiveWaitMs: 50},
		},
		live: &liveCloses{Pages: 3, Opened: 3, Refused: map[string]int{"0": 4, "429": 1}, Closes: []liveClose{
			{Page: 0, At: at(2 * time.Minute), Asked: true, BackAt: back(2*time.Minute + 1500*time.Millisecond)},
			{Page: 1, At: at(2 * time.Minute), Asked: true, BackAt: back(2*time.Minute + 500*time.Millisecond)},
			{Page: 1, At: at(9*time.Minute + 4*time.Second), Code: 1013, Reason: liveCheckUnanswered, BackAt: back(10*time.Minute + 52*time.Second)},
			{Page: 2, At: at(11 * time.Minute), Code: 1013, Reason: liveCheckUnanswered, BackAt: back(11*time.Minute + 2*time.Second)},
			{Page: 2, At: at(15*time.Minute + 30*time.Second), Code: 1012},
		}},
	}
	change(d)
	return d
}

func TestTheJudgeWantsEveryLivePageBackAndNoLoginCalledExpired(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*overloadData)
		fails  []string
	}{
		{"every page is back", func(*overloadData) {}, nil},
		{"a page that never opened", func(d *overloadData) { d.live.Opened = 2 }, []string{"every page comes back"}},
		{"a page that stays away", func(d *overloadData) { d.live.Closes[2].BackAt = nil }, []string{"every page comes back"}},
		{"a login called expired", func(d *overloadData) { d.live.Closes[2].Code, d.live.Closes[2].Reason = 4001, "credential expired" }, []string{"no login is called expired"}},
		{"a socket at its greatest age", func(d *overloadData) { d.live.Closes[2].Code, d.live.Closes[2].Reason = 4001, liveMaxAge }, nil},
		{"a check without an answer under load alone", func(d *overloadData) { d.live.Closes[3].At = d.steps[0].From.Add(13 * time.Minute) }, []string{"each check has its answer"}},
		{"a page that fell behind under load", func(d *overloadData) {
			d.live.Closes[3].At, d.live.Closes[3].Reason = d.steps[0].From.Add(13*time.Minute), ""
		}, nil},
		{"no live pages", func(d *overloadData) { d.live = nil }, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var failed []string
			for _, l := range liveRunOf(row.change).judgeLivePages() {
				if !l.Pass {
					failed = append(failed, l.Step)
				}
			}
			if !slices.Equal(failed, row.fails) {
				t.Errorf("the judge fails %v, want %v", failed, row.fails)
			}
		})
	}
}

func TestTheReportOfTheLivePagesCountsEachSpanOfTheFreezeApart(t *testing.T) {
	t.Parallel()
	got := liveRunOf(func(*overloadData) {}).liveReport().markdown()
	for _, want := range []string{
		"| before the freeze | 2: closed by the run | 1.5 s | 25 ms |",
		"| the freeze and the minute after it | 2: 1013 credential check unanswered | 22.0 s | 3000 ms |",
		"| from one minute after the freeze | 1: 1012 | 0.0 s | 50 ms |",
		"4 with 0, 1 with 429",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks %q:\n%s", want, got)
		}
	}
	shared := liveRunOf(func(d *overloadData) {
		for i := range d.pools {
			d.pools[i].Pools = []string{"requests"}
		}
	}).liveReport().markdown()
	if strings.Count(shared, "the build has no such pool") != 3 {
		t.Errorf("a build whose pages share the requests' pool is told a wait of their own:\n%s", shared)
	}
}

func TestTheWaitOfTheLivePoolIsTheHighestBucketThatGrew(t *testing.T) {
	t.Parallel()
	bucket := func(pool, le string) string {
		return metricKey(poolWaitBuckets+"_bucket", map[string]string{"pool": pool, "le": le})
	}
	first := map[string]float64{bucket("live", "0.5"): 10, bucket("live", "3"): 12, bucket("live", "+Inf"): 12, bucket("requests", "3"): 5}
	longest, before := livePoolWait(first, nil)
	if longest != 0 {
		t.Errorf("the first reading has no earlier one and gives %d ms", longest)
	}
	for _, row := range []struct {
		name           string
		half, three, n float64
		want           int64
	}{
		{"no wait", 10, 12, 12, 0},
		{"short waits alone", 14, 16, 16, 500},
		{"one long wait among short ones", 14, 17, 17, 3000},
		{"a wait beyond the last edge", 14, 16, 17, poolWaitBeyondMs},
	} {
		got, _ := livePoolWait(map[string]float64{bucket("live", "0.5"): row.half, bucket("live", "3"): row.three, bucket("live", "+Inf"): row.n, bucket("requests", "3"): 500}, before)
		if got != row.want {
			t.Errorf("%s: %d ms, want %d", row.name, got, row.want)
		}
	}
	if _, counts := livePoolWait(first, before); counts[math.Inf(1)] != 12 || len(counts) != 3 {
		t.Errorf("the reading keeps %v", counts)
	}
}
