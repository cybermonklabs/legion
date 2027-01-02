//go:build natslive && unix

package slice

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
	for _, c := range []struct {
		name, session string
		meanwhile     func()
		want          [2][]uint64
	}{
		{"two names take turns", twice, func() {}, [2][]uint64{own, issue}},
		{"another comes after the count", late, func() { rig.mail(late, "after the count") }, [2][]uint64{{waited}}},
		{"one is gone", holed, func() { rig.drop(bus.Stream, holes[1]) }, [2][]uint64{{holes[0], holes[2]}}},
	} {
		search := newOwnSearch(rig.js, c.session)
		counts, err := search.count(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		c.meanwhile()
		found, err := search.run(rig.ctx, counts)
		if err != nil || !slices.Equal(found[0], c.want[0]) || !slices.Equal(found[1], c.want[1]) {
			t.Errorf("%s: the search found %v, %v, want %v", c.name, found, err, c.want)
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

func newSlowSearches(t *testing.T, r *rig) *slowSearches {
	t.Helper()
	const prefix = "slow"
	s := &slowSearches{let: make(chan struct{})}
	var err error
	if s.js, err = jetstream.NewWithAPIPrefix(r.conn, prefix, jetstream.WithDefaultTimeout(50*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	pass := func(m *nats.Msg) {
		if bytes.Contains(m.Data, []byte("next_by_subj")) {
			s.mu.Lock()
			s.running, s.sent = s.running+1, s.sent+1
			s.most = max(s.most, s.running)
			s.mu.Unlock()
			select {
			case <-s.let:
			case <-r.ctx.Done():
				return
			}
			s.mu.Lock()
			s.running--
			s.mu.Unlock()
		}
		answer, err := r.conn.RequestWithContext(r.ctx, "$JS.API"+strings.TrimPrefix(m.Subject, prefix), m.Data)
		if err == nil {
			err = m.RespondMsg(&nats.Msg{Data: answer.Data, Header: answer.Header})
		}
		if err != nil && r.ctx.Err() == nil {
			t.Error(err)
		}
	}
	sub, err := r.conn.Subscribe(prefix+".>", func(m *nats.Msg) { go pass(m) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return s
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
			found, searched := search.run(rig.ctx, counts)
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
	slow := newSlowSearches(t, rig)
	search := newOwnSearch(slow.js, session)
	counts, err := search.count(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	cut := make(chan error, 1)
	go func() { _, err := search.run(ctx, counts); cut <- err }()
	slow.let <- struct{}{}
	testwait.Until(t, "the second search to reach the server", func() (int, bool) { _, _, sent := slow.counts(); return sent, sent == 2 })
	cancel()
	if err := testwait.Receive(t, "the cut search to end", cut); err == nil {
		t.Fatal("a search that was cut off gave no error")
	}
	slow.let <- struct{}{}
	go func() { slow.let <- struct{}{} }()
	found, err := search.run(rig.ctx, counts)
	if err != nil || !slices.Equal(found[0], want) {
		t.Errorf("the search found %v, %v, want %v", found[0], err, want)
	}
	if _, _, sent := slow.counts(); sent != 3 {
		t.Errorf("%d searches were sent for three messages of which one was cut off, want 3: the first is not searched for again, and the last is known", sent)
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
	rig.drop(bus.Stream, mail[1])
	rig.begins("second")
	after := rig.mail(session, "after the takeover")
	rig.untilEntries(session, jsonNumber(mail[0]), native.FanoutGapStoodStill, jsonNumber(mail[2]), jsonNumber(after))
}
