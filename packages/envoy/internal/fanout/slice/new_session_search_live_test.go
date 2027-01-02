//go:build natslive && unix

package slice

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMailFarAboveTheListIsLeftToTheSearch(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	rig.mail(rig.foreign(), "the log's first")
	if err := rig.raw.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: 2 * topReach}, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}
	mail := []uint64{rig.mail(session, "the one before"), rig.mail(session, "the newest")}
	slow := newSlowSearches(t, rig)
	close(slow.let)
	for list, want := range map[uint64]int{mail[1] - topReach - 1: 0, mail[1] - topReach: 2} {
		search := newOwnSearch(slow.js, session)
		if _, err := search.count(rig.ctx); err != nil {
			t.Fatal(err)
		}
		_, _, before := slow.counts()
		waits, err := search.reaches(rig.ctx, 1, list)
		_, _, after := slow.counts()
		if err != nil || waits != (want == 0) || after-before != want {
			t.Errorf("with the newest message %d numbers above the list, mail waits: %v, %v, and %d requests went out from the list on, want %d", mail[1]-list, waits, err, after-before, want)
		}
	}
}

func TestASearchFindsTheMailThatTheCountsCover(t *testing.T) {
	rig := newRig(t)
	twice, late, holed := rig.name(0), rig.name(1), rig.name(2)
	dispatch, err := native.DispatchAgentSubject("ACME", twice)
	if err != nil {
		t.Fatal(err)
	}
	own := []uint64{rig.mail(twice, "one"), 0, 0}
	issue := []uint64{rig.publish(dispatch, "two"), 0}
	waited := rig.mail(late, "waits alone")
	own[1] = rig.mail(twice, "three")
	holes := []uint64{rig.mail(holed, "first"), rig.mail(holed, "in the middle"), rig.mail(holed, "last")}
	issue[1] = rig.publish(dispatch, "four")
	own[2] = rig.mail(twice, "five")
	list := rig.mail(rig.foreign(), "stands where the lists do")
	for _, c := range []struct {
		name, session string
		log           jetstream.JetStream
		meanwhile     func()
		want          [2][]uint64
	}{
		{"two names take turns", twice, rig.js, func() {}, [2][]uint64{own, issue}},
		{"another comes after the count", late, rig.js, func() { rig.mail(late, "after the count") }, [2][]uint64{{waited}}},
		{"one is gone", holed, rig.without(holes[1]), func() {}, [2][]uint64{{holes[0], holes[2]}}},
	} {
		search := newOwnSearch(c.log, c.session)
		counts, err := search.count(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		c.meanwhile()
		found, err := search.run(rig.ctx, counts, list)
		if err != nil || !slices.Equal(found[0], c.want[0]) || !slices.Equal(found[1], c.want[1]) {
			t.Errorf("%s: the search found %v, %v, want %v", c.name, found, err, c.want)
		}
	}
}

func TestMailFromTheListOnNeedsNoSearch(t *testing.T) {
	rig := newRig(t)
	later, waits := rig.name(0), rig.name(1)
	rig.mail(waits, "before the list")
	list := rig.mail(rig.foreign(), "stands where the lists do")
	var want []uint64
	for range 3 {
		want = append(want, rig.mail(later, "after the list"))
		rig.mail(waits, "after the list")
	}
	searching <- struct{}{}
	defer func() { <-searching }()
	for session, waiting := range map[string]bool{later: false, waits: true} {
		search := newOwnSearch(rig.js, session)
		counts, err := search.count(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := search.reaches(rig.ctx, 1, list); err != nil || got != waiting {
			t.Errorf("mail from before the list waits for %s: %v, %v, want %v", session, got, err, waiting)
		}
		if waiting {
			continue
		}
		if found, err := search.run(rig.ctx, counts, list); err != nil || !slices.Equal(found[0], want) {
			t.Errorf("with another search running, the mail from the list on is %v, %v, want %v", found[0], err, want)
		}
	}
}

// slowSearches passes requests on to JetStream, those that search by a name only once the test lets them.
type slowSearches struct {
	js  jetstream.JetStream
	let chan struct{}

	mu                  sync.Mutex
	running, most, sent int
}

func (s *slowSearches) counts() (running, most, sent int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running, s.most, s.sent
}

func (s *slowSearches) runs(more int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running += more
	s.sent += max(more, 0)
	s.most = max(s.most, s.running)
}

func newSlowSearches(t *testing.T, r *rig) *slowSearches {
	t.Helper()
	s := &slowSearches{let: make(chan struct{})}
	through := r.intercepted("slow", func(target string, req *nats.Msg) bool {
		if !bytes.Contains(req.Data, []byte("next_by_subj")) {
			return false
		}
		s.runs(1)
		go func() {
			select {
			case <-s.let:
				s.runs(-1)
				_ = r.conn.PublishRequest(target, req.Reply, req.Data)
			case <-r.ctx.Done():
			}
		}()
		return true
	})
	var err error
	if s.js, err = jetstream.NewWithAPIPrefix(r.conn, through.Options().APIPrefix, jetstream.WithDefaultTimeout(50*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	return s
}

// without gives a JetStream where message seq of the log is gone. The log itself lets nobody delete one.
func (r *rig) without(seq uint64) jetstream.JetStream {
	r.t.Helper()
	return r.intercepted("without", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+bus.Stream {
			return false
		}
		go func() {
			answer, err := r.conn.RequestWithContext(r.ctx, target, req.Data)
			if err != nil {
				return
			}
			if bytes.Contains(answer.Data, []byte(`"seq":`+jsonNumber(seq)+`,`)) {
				var asked map[string]any
				if err := json.Unmarshal(req.Data, &asked); err != nil {
					r.t.Error(err)
				}
				if asked["next_by_subj"] == nil {
					_ = req.Respond([]byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`))
					return
				}
				asked["seq"] = seq + 1
				further, _ := json.Marshal(asked)
				_ = r.conn.PublishRequest(target, req.Reply, further)
				return
			}
			_ = req.Respond(answer.Data)
		}()
		return true
	})
}

func TestOneSearchRunsAtATimeAndIsNotSentAgain(t *testing.T) {
	rig := newRig(t)
	sessions := []string{rig.name(0), rig.name(1)}
	want := map[string][]uint64{}
	for range 3 {
		for _, session := range sessions {
			want[session] = append(want[session], rig.mail(session, "waits"))
		}
	}
	list := rig.mail(rig.foreign(), "stands where the lists do")
	slow := newSlowSearches(t, rig)
	type result struct {
		session string
		found   []uint64
		err     error
	}
	ended := make(chan result, len(sessions))
	for _, session := range sessions {
		go func() {
			search := newOwnSearch(slow.js, session)
			counts, err := newOwnSearch(rig.js, session).count(rig.ctx)
			if err == nil {
				_, err = search.count(rig.ctx)
			}
			found, searched := search.run(rig.ctx, counts, list)
			if err == nil {
				err = searched
			}
			ended <- result{session, found[0], err}
		}()
	}
	for search := 1; search <= 2*len(sessions); search++ {
		testwait.Until(t, "the next search to reach the server", func() (int, bool) { _, _, sent := slow.counts(); return sent, sent >= search })
		time.Sleep(4 * slow.js.Options().DefaultTimeout)
		slow.let <- struct{}{}
	}
	for range sessions {
		got := testwait.Receive(t, "a search to end", ended)
		if got.err != nil || !slices.Equal(got.found, want[got.session]) {
			t.Errorf("the search for %s found %v, %v, want %v", got.session, got.found, got.err, want[got.session])
		}
	}
	if running, most, sent := slow.counts(); running != 0 || most != 1 || sent != 2*len(sessions) {
		t.Errorf("%d searches were sent, up to %d at a time, with %d left running, want %d one after another", sent, most, running, 2*len(sessions))
	}
}

func TestASearchGoesOnFromWhatItFound(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	var want []uint64
	for range 3 {
		want = append(want, rig.mail(session, "waits"))
	}
	list := rig.mail(rig.foreign(), "stands where the lists do")
	slow := newSlowSearches(t, rig)
	search := newOwnSearch(slow.js, session)
	counts, err := search.count(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	cut := make(chan error, 1)
	go func() { _, err := search.run(ctx, counts, list); cut <- err }()
	slow.let <- struct{}{}
	testwait.Until(t, "the second search to reach the server", func() (int, bool) { _, _, sent := slow.counts(); return sent, sent == 2 })
	cancel()
	if err := testwait.Receive(t, "the cut search to end", cut); err == nil {
		t.Fatal("a search that was cut off gave no error")
	}
	slow.let <- struct{}{}
	go func() { slow.let <- struct{}{} }()
	found, err := search.run(rig.ctx, counts, list)
	if err != nil || !slices.Equal(found[0], want) {
		t.Errorf("the search found %v, %v, want %v", found[0], err, want)
	}
	if _, _, sent := slow.counts(); sent != 3 {
		t.Errorf("%d searches were sent for three messages of which one was cut off, want 3: the first is not searched for again, and the last is known", sent)
	}
}

func TestASearchWithoutAnAnswerGetsTwiceAsLong(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	want := []uint64{rig.mail(session, "waits"), rig.mail(session, "waits too")}
	list := rig.mail(rig.foreign(), "stands where the lists do")
	slow := newSlowSearches(t, rig)
	search := newOwnSearch(slow.js, session)
	counts, err := search.count(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	const limit = 100 * time.Millisecond
	search.names[0].limit = limit
	for try := range 2 {
		began := time.Now()
		if _, err := search.run(rig.ctx, counts, list); !unanswered.Is(err) || time.Since(began) < limit<<try {
			t.Fatalf("try %d ended after %s with %v, want no answer within %s", try, time.Since(began), err, limit<<try)
		}
		slow.let <- struct{}{}
	}
	search.names[0].limit = longestSearch / 2
	go func() { slow.let <- struct{}{} }()
	if found, err := search.run(rig.ctx, counts, list); err != nil || !slices.Equal(found[0], want) {
		t.Errorf("the search found %v, %v, want %v", found[0], err, want)
	}
}

func TestASearchHoldsUpNoOtherSessionOfTheSlice(t *testing.T) {
	const window = 32
	rig := newRig(t)
	waits, busy := rig.name(0), rig.name(1)
	mail := map[string][]string{waits: {jsonNumber(rig.mail(waits, "before the list"))}}
	run := rig.served(rig.take("first"), func(cfg *Config, _ *Dependencies) { cfg.Window = window })
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	run.holds.beforeCompare = func(string) { <-release }
	run.begin()
	rig.list(waits)
	rig.list(busy)
	for range 3 * window {
		mail[busy] = append(mail[busy], jsonNumber(rig.mail(busy, "while the search goes on")))
	}
	rig.untilEntries(busy, mail[busy]...)
	if got := rig.entriesOf(waits); len(got) != 0 {
		t.Fatalf("the session that waits for the search has %v already", got)
	}
	once.Do(func() { close(release) })
	mail[waits] = append(mail[waits], jsonNumber(rig.mail(waits, "after the search")))
	rig.untilEntries(waits, mail[waits]...)
}

func TestAMessageGoneFromTheMiddleIsToldByANewOwner(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	mail := []uint64{rig.mail(session, "one"), rig.mail(session, "two"), rig.mail(session, "three")}
	held := make(chan route.Copy, len(mail))
	var copies atomic.Int64
	run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
		d.Writer = heldWriter{Writer: d.Writer, held: held, holds: func(c route.Copy) bool { return c.Session == session && copies.Add(1) > 1 }}
	})
	run.begin()
	rig.list(session)
	testwait.Receive(t, "the second copy to be handed out", held)
	rig.untilEntries(session, jsonNumber(mail[0]))
	run.passes()
	run.kill()
	testwait.Receive(t, "the first owner to end", run.ended)
	rig.served(rig.take("second"), func(_ *Config, d *Dependencies) { d.Log = rig.without(mail[1]) }).begin()
	after := rig.mail(session, "after the takeover")
	rig.untilEntries(session, jsonNumber(mail[0]), native.FanoutGapStoodStill, jsonNumber(mail[2]), jsonNumber(after))
}
