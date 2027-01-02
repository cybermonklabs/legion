//go:build natslive

package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type disklessHost struct {
	t       *testing.T
	begin   time.Time
	wants   []string
	session func() *nativeclient.Session
	keeps   func(nativeclient.SessionNews) bool
	answers func(text string) *nativeclient.Answer

	mu       sync.Mutex
	ids      int
	lines    []string
	kept     []func(error)
	compared bool
}

func (h *disklessHost) says(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
	h.t.Logf("%6.2f %s", time.Since(h.begin).Seconds(), h.lines[len(h.lines)-1])
}

func (h *disklessHost) has(part string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.lines, func(l string) bool { return strings.Contains(l, part) })
}

func (h *disklessHost) count(part string) (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.lines {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

func (h *disklessHost) change(topic string, ends bool) nativeclient.TopicChange {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ids++
	return nativeclient.TopicChange{ID: fmt.Sprint("c", h.ids), Topic: topic, Ends: ends}
}

func gapText(g *nativeclient.SessionGap) string {
	return fmt.Sprintf("gap id=%s kind=%s since=%+v slept=%v", g.Gap.GapID, g.Gap.Kind, g.Gap, g.FollowsSlept)
}

func (h *disklessHost) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	var text string
	switch m := item.Mail; {
	case m.Message != nil:
		text = fmt.Sprintf("message event_id=%s text=%s seq=%d", m.Message.Envelope.EventID, m.Message.Envelope.PayloadSummary, m.Message.Mail.Seq)
	case m.Unreadable != nil:
		text = "unreadable " + m.Unreadable.MessageID
	default:
		text = gapText(m.Gap)
	}
	h.says("Give %s", text)
	a := &nativeclient.Handled
	if h.answers != nil {
		a = h.answers(text)
	}
	if a != nil {
		answer(*a)
	}
	return nil
}

func (h *disklessHost) Tell(w nativeclient.Word) { h.says("Tell %+v", w) }

func (h *disklessHost) Save(_ context.Context, n nativeclient.SessionNews, stored func(error)) {
	var said []string
	if n.List != nil {
		said = append(said, fmt.Sprintf("list=%q leavesOut=%v takenOff=%v untold=%q", n.List.Topics, n.List.LeavesOut, n.List.TakenOff, n.List.Untold))
	}
	if n.Gap != nil {
		said = append(said, gapText(n.Gap))
	}
	said = append(said, fmt.Sprintf("answered=%q refused=%+v takenOff=%+v takenOn=%+v gone=%v asked=%v askOver=%v missing=%+v changes=%+v",
		n.Answered, n.Refused, n.TakenOff, n.TakenOn, n.FollowsGone, n.ListWasAsked, n.ListAskIsOver, n.Missing, n.Changes))
	h.says("Save %s", strings.Join(said, " | "))
	if n.List != nil && !h.compared {
		h.compared = true
		var changes []nativeclient.TopicChange
		for _, topic := range h.wants {
			if !slices.Contains(n.List.Topics, topic) {
				changes = append(changes, h.change(topic, false))
			}
		}
		for _, topic := range n.List.Topics {
			if !slices.Contains(h.wants, topic) {
				changes = append(changes, h.change(topic, true))
			}
		}
		if len(changes) > 0 {
			h.says("Change %+v", changes)
			h.session().Change(changes...)
		}
	}
	if h.keeps != nil && h.keeps(n) {
		h.says("keeps the Save without an answer")
		h.mu.Lock()
		h.kept = append(h.kept, stored)
		h.mu.Unlock()
		return
	}
	stored(nil)
}

func (h *disklessHost) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	var changes []nativeclient.TopicChange
	for _, topic := range h.wants {
		changes = append(changes, h.change(topic, false))
	}
	h.says("WholeList -> %+v", changes)
	answer(changes, true, nil)
}

type disklessProgram struct {
	*disklessHost
	s *nativeclient.Session
}

func (m *realMail) diskless(name string, change func(*disklessHost), topics ...string) *disklessProgram {
	m.t.Helper()
	m.t.Logf("=== start %s with %q", name, topics)
	h := &disklessHost{t: m.t, begin: time.Now(), wants: topics}
	p := &disklessProgram{disklessHost: h}
	ready := make(chan struct{})
	h.session = func() *nativeclient.Session { <-ready; return p.s }
	if change != nil {
		change(h)
	}
	config := m.program(m.mine).config
	config.Host, config.ClientInstanceID = h, name
	config.Mail = &nativeclient.SessionMail{ListConfirmedAt: time.Now()}
	s, err := nativeclient.Start(config)
	if err != nil {
		m.t.Fatal(err)
	}
	p.s = s
	close(ready)
	m.t.Cleanup(s.Close)
	return p
}

func (m *realMail) settledOn(p *disklessProgram, topics ...string) {
	m.t.Helper()
	m.awaits(fmt.Sprintf("the service holds %q and nothing is missing", topics), func() bool {
		got := slices.Sorted(slices.Values(m.list(mySession).Topics))
		return slices.Equal(got, slices.Sorted(slices.Values(topics))) && !p.s.MailStatus().NothingMissingAt[mySession].IsZero()
	})
}

func (m *realMail) logsTheRecord(when string) {
	m.t.Helper()
	_, numbers := m.record(mySession)
	m.t.Logf("    the service's record %s: place=%+v gaps=%+v noted=%+v", when, numbers.Place, numbers.Gaps, numbers.NotedLost)
}

func TestPlay_RestartsWithoutADisk(t *testing.T) {
	m := startRealMail(t)
	p := m.diskless("first", nil, acmeTopic)
	m.settledOn(p, acmeTopic)
	m.logsTheRecord("after the first start")
	if n := p.count("gap id="); n != 1 {
		t.Errorf("FIRST START: %d gaps, want 1", n)
	}
	m.comments("ACME", "one")
	m.awaits("one comes", func() bool { return p.has("text=one") })
	m.awaits("one is confirmed", func() bool { _, n := m.record(mySession); return n.Place.Seq != 0 })
	p.s.Stop(testnats.Context(t))

	m.comments("ACME", "two, while stopped")
	p = m.diskless("second", nil, acmeTopic)
	m.awaits("two comes", func() bool { return p.has("text=two") })
	m.settledOn(p, acmeTopic)
	if p.has("WholeList") || p.has("gap id=") || p.has("text=one") {
		t.Error("RESTART: a WholeList, a gap or the confirmed message came")
	}
	p.s.Stop(testnats.Context(t))

	m.comments("ACME", "three, owed for the dropped topic")
	p = m.diskless("third", nil, opsTopic)
	m.settledOn(p, opsTopic)
	m.awaits("three comes", func() bool { return p.has("text=three") })
	m.comments("OPS", "four")
	m.awaits("four comes", func() bool { return p.has("text=four") })
	if p.has("WholeList") || p.has("gap id=") {
		t.Error("RESTART WITH ANOTHER LIST: a WholeList or a gap came")
	}
	m.logsTheRecord("after the restart with another list")
}

func TestPlay_AwayUntilMailHasExpired(t *testing.T) {
	m := startRealMail(t)
	p := m.diskless("first", nil, acmeTopic)
	m.settledOn(p, acmeTopic)
	m.comments("ACME", "one")
	m.awaits("one is confirmed", func() bool { _, n := m.record(mySession); return n.Place.Seq != 0 })
	p.s.Stop(testnats.Context(t))

	for _, text := range []string{"lost a", "lost b", "kept"} {
		m.comments("ACME", text)
	}
	copies := m.copies(mySession)
	last := copies[len(copies)-1]
	if err := m.js.PurgeStream(native.MailboxStream, &nats.StreamPurgeRequest{Sequence: last.Seq}); err != nil {
		t.Fatal(err)
	}
	never := func(text string) *nativeclient.Answer {
		if strings.HasPrefix(text, "gap") {
			return nil
		}
		return &nativeclient.Handled
	}
	p = m.diskless("back, and dies before the gap is handled", func(h *disklessHost) {
		h.answers = never
		h.keeps = func(n nativeclient.SessionNews) bool { return n.Gap != nil }
	}, acmeTopic)
	m.awaits("the gap comes", func() bool { return p.has("gap id=") })
	testwait.Eventually(t, "what follows the open gap", func() bool { return p.has("text=kept") || time.Since(p.begin) > 8*time.Second })
	t.Logf("    with the gap open, the kept message came: %v", p.has("text=kept"))
	m.logsTheRecord("while the gap is open")
	p.s.Close()

	p = m.diskless("back again", nil, acmeTopic)
	m.awaits("the gap comes again", func() bool { return p.has("gap id=") })
	m.settledOn(p, acmeTopic)
	m.logsTheRecord("after the gap is handled")
	p.s.Stop(testnats.Context(t))

	p = m.diskless("once more", nil, acmeTopic)
	m.settledOn(p, acmeTopic)
	if p.has("gap id=") {
		t.Error("the handled gap came again")
	}
}

func TestPlay_DiesWithTheFirstGapOpen(t *testing.T) {
	m := startRealMail(t)
	p := m.diskless("first, and dies before its Save is answered", func(h *disklessHost) {
		h.keeps = func(n nativeclient.SessionNews) bool { return n.Gap != nil }
	}, acmeTopic)
	m.awaits("the gap comes", func() bool { return p.has("gap id=") })
	m.comments("ACME", "one")
	testwait.Eventually(t, "what follows the open gap", func() bool { return p.has("text=one") || time.Since(p.begin) > 8*time.Second })
	t.Logf("    with the Save open, the message came: %v", p.has("text=one"))
	m.logsTheRecord("while the Save is open")
	p.s.Close()

	p = m.diskless("second", nil, acmeTopic)
	m.awaits("the gap comes again", func() bool { return p.has("gap id=") })
	m.awaits("one comes", func() bool { return p.has("text=one") })
	m.settledOn(p, acmeTopic)
	m.logsTheRecord("after the gap is handled")
	p.s.Stop(testnats.Context(t))

	p = m.diskless("third", nil, acmeTopic)
	m.settledOn(p, acmeTopic)
	if p.has("gap id=") {
		t.Error("the handled gap came again")
	}
}
