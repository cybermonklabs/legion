//go:build natslive && unix

package slice

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) leftSearching(session string) (owner *served, goOn func()) {
	r.t.Helper()
	due, release := make(chan string, 1), make(chan struct{})
	owner = r.served(r.take("first"), nil)
	owner.holds.beforeCompare = func(session string) {
		due <- session
		<-release
	}
	owner.begin()
	r.list(session)
	testwait.Receive(r.t, "the first owner's search", due)
	r.passed(r.mail(r.foreign(), "passes the list"))
	return owner, sync.OnceFunc(func() { close(release) })
}

func (s *served) ends(goOn func()) {
	s.r.t.Helper()
	s.passes()
	s.kill()
	goOn()
	testwait.Receive(s.r.t, "the owner to end", s.ended)
}

func TestARecountThatIsRefusedOnceLosesNoMail(t *testing.T) {
	rig := newRig(t)
	session := rig.name(0)
	dispatch, err := native.DispatchAgentSubject("ACME", session)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{jsonNumber(rig.publish(dispatch, "from Dispatch")), jsonNumber(rig.mail(session, "from an agent"))}
	first, goOn := rig.leftSearching(session)
	first.ends(goOn)
	var refused atomic.Bool
	log := rig.intercepted("refusing", func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.INFO."+bus.Stream || !bytes.Contains(req.Data, []byte(native.DispatchAgentPrefix)) || !refused.CompareAndSwap(false, true) {
			return false
		}
		_ = req.Respond([]byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
		return true
	})
	rig.served(rig.take("second"), func(_ *Config, d *Dependencies) { d.Log = log }).begin()
	rig.untilEntries(session, append(want, jsonNumber(rig.mail(session, "after the takeover")))...)
	if !refused.Load() {
		t.Error("no question of the second owner was refused")
	}
}

func TestThePassOfAMarkFromBeforeTheCountNeitherEndsNorRewritesTheCountedOne(t *testing.T) {
	const window = 8
	rig := newRig(t)
	name := rig.name(0)
	want := []string{jsonNumber(rig.mail(name, "before its first list"))}
	first := rig.served(rig.take("first"), func(cfg *Config, _ *Dependencies) { cfg.Window = window })
	counted, count := make(chan string, 1), make(chan struct{})
	first.holds.afterCount = func(session string) {
		counted <- session
		<-count
	}
	first.begin()
	rig.list(name)
	testwait.Receive(t, "the count of the waiting mail", counted)
	for range window {
		want = append(want, jsonNumber(rig.mail(name, "while its mail is counted")))
	}
	before := rig.markOf(name)
	if before.NewSession != nil {
		t.Fatalf("the mark %+v holds counts already", before)
	}
	first.ends(func() { close(count) })

	second := rig.served(rig.take("second"), nil)
	due, pass, search := make(chan string, 1), make(chan struct{}), make(chan struct{})
	passGoesOn, searchEnds := sync.OnceFunc(func() { close(pass) }), sync.OnceFunc(func() { close(search) })
	defer searchEnds()
	defer passGoesOn()
	second.readable = func() bool { <-pass; return true }
	second.holds.beforeCompare = func(session string) {
		due <- session
		<-search
	}
	second.begin()
	testwait.Receive(t, "the second owner's search", due)
	passGoesOn()
	testwait.Until(t, "the pass to have left the session", func() (int, bool) { behind := second.pass.Values().Behind; return behind, behind == 0 })
	if err := second.RewriteBehind(rig.ctx, name, before); !errors.Is(err, ErrNotBehind) {
		t.Errorf("a new position for the mark from before the count gives %v, want %v", err, ErrNotBehind)
	}
	second.untilSession(name, "the slice to have no write of a mark open", func(*session) bool { return len(second.core.marks) == 0 && !second.core.ownerBusy })
	if !rig.hasMark(name) || rig.markOf(name).NewSession == nil {
		t.Errorf("while the search goes on the session has a mark: %v, want the counted one", rig.hasMark(name))
	}
	searchEnds()
	rig.untilEntries(name, append(want, jsonNumber(rig.mail(name, "after the search")))...)
}

func TestAGapWithNoMailBehindItHoldsItsMark(t *testing.T) {
	rig := newRig(t)
	name := rig.name(0)
	rig.mail(rig.foreign(), "the log's first")
	gone := rig.mail(name, "the only one that waits")
	first, goOn := rig.leftSearching(name)
	first.ends(func() {
		rig.endLogBelow(gone + 1)
		goOn()
	})

	held := make(chan route.Copy, 8)
	second := rig.served(rig.take("second"), func(_ *Config, d *Dependencies) {
		d.Writer = heldWriter{Writer: d.Writer, held: held, holds: func(route.Copy) bool { return true }}
	})
	second.begin()
	if gap := testwait.Receive(t, "the gap to be handed out", held); gap.Kind != native.SessionLiveGap {
		t.Fatalf("the second owner hands out %+v, want the gap", gap)
	}
	second.untilSession(name, "the pass to have caught up", func(s *session) bool { return s.behind == nil || s.behind.joined })
	second.untilSession(name, "the slice to have no write of a mark open", func(*session) bool { return len(second.core.marks) == 0 && !second.core.ownerBusy })
	if !rig.hasMark(name) {
		t.Errorf("the mark has ended while the gap about message %d is not stored", gone)
	}
	second.ends(func() {})
	rig.begins("third")
	rig.untilEntries(name, native.FanoutGapBeforeFirstCopy, jsonNumber(rig.mail(name, "after the takeover")))
}
