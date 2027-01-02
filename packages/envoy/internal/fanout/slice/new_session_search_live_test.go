//go:build natslive && unix

package slice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMailFarAboveTheListIsLeftToTheSearch(t *testing.T) {
	const reach = 3
	rig := newRig(t)
	session := rig.name(0)
	for range reach {
		rig.mail(rig.foreign(), "before it")
	}
	mail := []uint64{rig.mail(session, "the one before"), rig.mail(session, "the newest")}
	slow := newSlowSearches(t, rig)
	close(slow.let)
	for list, want := range map[uint64]int{mail[1] - reach - 1: 0, mail[1] - reach: 2} {
		search := newOwnSearch(slow.js, session)
		search.reach = reach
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
	twice, late, holed, ended := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	rig.mail(ended, "ends after the count")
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
		{"all have ended since the count", ended, rig.js, func() { rig.endLogBelow(own[0] + 1) }, [2][]uint64{}},
	} {
		search := newOwnSearch(c.log, c.session)
		counts, err := search.count(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		c.meanwhile()
		if waits, err := search.reaches(rig.ctx, 1, list); err != nil || !waits {
			t.Errorf("%s: a counted message can stand below the list: %v, %v, want true", c.name, waits, err)
		}
		found, err := search.run(rig.ctx, counts, list)
		if err != nil || !slices.Equal(found[0], c.want[0]) || !slices.Equal(found[1], c.want[1]) {
			t.Errorf("%s: the search found %v, %v, want %v", c.name, found, err, c.want)
		}
	}
}

func TestACountCoversNoMailAboveItsNumber(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	list := rig.mail(rig.foreign(), "stands where the list does")
	var mail atomic.Uint64
	js := rig.intercepted("counting", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.INFO."+bus.Stream || !bytes.Contains(req.Data, []byte(contracts.LegacyAgentSubject(session))) || mail.Load() != 0 {
			return false
		}
		before, err := rig.js.Stream(rig.ctx, bus.Stream)
		if err != nil {
			t.Error(err)
			return false
		}
		mail.Store(rig.mail(session, "while the log's leader counts"))
		answer, err := rig.conn.RequestWithContext(rig.ctx, target, req.Data)
		if err != nil {
			t.Error(err)
			return false
		}
		last := before.CachedInfo().State.LastSeq
		_ = req.Respond(bytes.Replace(answer.Data, []byte(`"last_seq":`+jsonNumber(last+1)+`,`), []byte(`"last_seq":`+jsonNumber(last)+`,`), 1))
		return true
	})
	search := newOwnSearch(js, session)
	counts, err := search.count(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	found, err := search.run(rig.ctx, counts, list)
	if err != nil || mail.Load() == 0 || fewerThan(counts, found) || !slices.Equal(found[0], []uint64{mail.Load()}) {
		t.Errorf("mail %d came between the log's last number and the count: the counts are %+v, and the search found %v, %v", mail.Load(), counts, found, err)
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

func (r *rig) without(seq uint64) jetstream.JetStream {
	r.t.Helper()
	return r.withoutUntil(seq, new(atomic.Bool))
}

func (r *rig) withoutUntil(seq uint64, back *atomic.Bool) jetstream.JetStream {
	r.t.Helper()
	return r.intercepted("without", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+bus.Stream || back.Load() {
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

func TestASearchWhoseConnectionEndsIsSentAgainOnlyOnOneThatOutlivesIt(t *testing.T) {
	rig := newRig(t)
	cut, other := rig.name(0), rig.name(1)
	want := map[string][]uint64{}
	for range 2 {
		for _, session := range []string{cut, other} {
			want[session] = append(want[session], rig.mail(session, "waits"))
		}
	}
	list := rig.mail(rig.foreign(), "stands where the lists do")
	slow := newSlowSearches(t, rig)
	conn := testnats.Connect(t, rig.conn.ConnectedUrl(), nats.NoReconnect())
	js, err := jetstream.NewWithAPIPrefix(conn, slow.js.Options().APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	counted := func(js jetstream.JetStream, session string) (*ownSearch, native.FanoutNewSession) {
		search := newOwnSearch(js, session)
		counts, err := search.count(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return search, counts
	}
	search, counts := counted(js, cut)
	search.limit = time.Second
	began, ended := time.Now(), make(chan error, 1)
	go func() { _, err := search.run(rig.ctx, counts, list); ended <- err }()
	testwait.Until(t, "the search to reach the server", func() (int, bool) { _, _, sent := slow.counts(); return sent, sent == 1 })
	conn.Close()
	if err := testwait.Receive(t, "the cut search to end", ended); !errors.Is(err, errSearchUnanswered) {
		t.Fatalf("the search whose connection ended gave %v, want %v", err, errSearchUnanswered)
	}
	close(slow.let)
	next, others := counted(slow.js, other)
	if found, err := next.run(rig.ctx, others, list); err != nil || !slices.Equal(found[0], want[other]) || time.Since(began) < search.limit {
		t.Errorf("the next session's search found %v, %v after %s, want %v no earlier than %s after the first went out", found[0], err, time.Since(began), want[other], search.limit)
	}
	search.js, search.log = slow.js, look.NewStreamLeader(slow.js, bus.Stream)
	stands := search.limit - 1
	search.stands = func() time.Duration { return stands }
	if _, err := search.run(rig.ctx, counts, list); !errors.Is(err, errShortConnection) {
		t.Errorf("on a connection that ends too soon the search gave %v, want %v", err, errShortConnection)
	}
	if _, _, sent := slow.counts(); sent != 2 {
		t.Errorf("%d searches were sent, want the first of each session", sent)
	}
	stands = search.limit
	if found, err := search.run(rig.ctx, counts, list); err != nil || !slices.Equal(found[0], want[cut]) {
		t.Errorf("the search found %v, %v, want %v", found[0], err, want[cut])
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
	list := rig.list(waits)
	rig.list(busy)
	for range 3 * window {
		mail[busy] = append(mail[busy], jsonNumber(rig.mail(busy, "while the search goes on")))
	}
	rig.untilEntries(busy, mail[busy]...)
	if got := rig.entriesOf(waits); len(got) != 0 {
		t.Fatalf("the session that waits for the search has %v already", got)
	}
	if owing, err := run.Owing(rig.ctx); err != nil || owing.Owed.Seq != list || owing.Late.Seq != 0 {
		t.Errorf("while the search goes on the slice owes mail from message %d and is late from %d (%v), want %d, the list, and nothing late", owing.Owed.Seq, owing.Late.Seq, err, list)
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

func TestABrokenHeaderHoldsUpNeitherTheSliceNorTheMailBesideIt(t *testing.T) {
	rig := newRig(t)
	above, below := rig.name(0), rig.name(1)
	broken := func(session string) {
		before := rig.lastOf(bus.Stream)
		testnats.PublishHeaderBlock(t, rig.conn.ConnectedUrl(), "", contracts.LegacyAgentSubject(session), []byte("NATS/1.0\r\nno colon\r\n\r\n"), []byte("under a broken header"))
		testwait.Until(t, "the message to be stored", func() (uint64, bool) { now := rig.lastOf(bus.Stream); return now, now > before })
	}
	good := map[string]string{above: jsonNumber(rig.mail(above, "below the broken one"))}
	broken(above)
	broken(below)
	good[below] = jsonNumber(rig.mail(below, "above the broken one"))
	rig.begins("first")
	rig.list(above)
	rig.list(below)
	after := map[string]uint64{}
	for _, session := range []string{above, below} {
		after[session] = rig.mail(session, "after the list")
	}
	rig.untilEntries(above, good[above], native.FanoutGapCopyMissing, jsonNumber(after[above]))
	rig.untilEntries(below, native.FanoutGapCopyMissing, good[below], jsonNumber(after[below]))
	broken(rig.foreign())
	last := rig.mail(below, "above another slice's broken one")
	rig.untilEntries(below, native.FanoutGapCopyMissing, good[below], jsonNumber(after[below]), jsonNumber(last))
	rig.passed(last)
}

type signAtTheMissing struct {
	Look
	due, given atomic.Bool
	note       func()
}

func (s *signAtTheMissing) Place(ctx context.Context, place look.Place) (look.Look, error) {
	if s.due.Load() && s.given.CompareAndSwap(false, true) {
		if s.note == nil {
			return look.Look{Verdict: look.Sign}, nil
		}
		s.note()
	}
	return s.Look.Place(ctx, place)
}

func TestMailThatTheSearchMissesIsNotLostWhileTheLogShowsASign(t *testing.T) {
	for name, c := range map[string]struct {
		aside      int
		duringLook bool
	}{
		"at the slice's own place":                      {},
		"that another slice has noted":                  {aside: 1},
		"that another slice notes while this one looks": {aside: 1, duringLook: true},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t)
			waiting, noted := rig.name(0), rig.slice+c.aside
			mail := []uint64{rig.mail(waiting, "one"), rig.mail(waiting, "two"), rig.mail(waiting, "three")}
			var back atomic.Bool
			sign := &signAtTheMissing{}
			run := rig.served(rig.take("first"), func(_ *Config, d *Dependencies) {
				d.Log = rig.withoutUntil(mail[1], &back)
				sign.Look, d.Look = d.Look, sign
			})
			noteOfAnother := sync.OnceFunc(func() {
				rig.otherSign(noted, native.FanoutSign{Store: rig.logID, Seq: 1, PublicationDigest: messageID, StoredAt: 1})
				run.untilSession(waiting, "the slice to know of the note", func(*session) bool { return run.core.signed })
			})
			if c.duringLook {
				sign.note = noteOfAnother
			}
			run.holds.beforeCompare = func(string) {
				if c.aside != 0 && !c.duringLook {
					noteOfAnother()
					return
				}
				sign.due.Store(true)
			}
			run.begin()
			rig.passed(rig.mail(rig.foreign(), "the message at the place"))
			rig.list(waiting)
			rig.stoppedFor(native.FanoutStopSignNote)
			_, revision, err := rig.states.ReadSign(rig.ctx, noted)
			if err != nil {
				t.Fatal(err)
			}
			if got := rig.entriesOf(waiting); !rig.hasMark(waiting) || len(got) != 0 {
				t.Fatalf("while the sign stands the session has a mark: %v, and the entries %v, want the mark alone", rig.hasMark(waiting), got)
			}
			back.Store(true)
			rig.endSign(noted, revision)
			rig.untilEntries(waiting, jsonNumber(mail[0]), jsonNumber(mail[1]), jsonNumber(mail[2]))
		})
	}
}
