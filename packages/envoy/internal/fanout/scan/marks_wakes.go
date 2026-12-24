package scan

import (
	"cmp"
	"context"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The marked wakes. Each WriteMarkWake the core decides is stored on its owner's lane in
// ENVOY_NOTIFICATIONS as a marked_mail message naming only the session and its oldest waiting time:
// a copy wake once every copy of the source that owed it is stored, and a check of absence's
// re-wake or lapse wake at that check. A project wake (protocol.WriteWake) keeps its own path and
// never reaches an owner lane.

// routeWakes keeps the mark wakes of writes, a decided source's, on o, whose store sends them once
// its copies are stored, and hands each project wake to its test seam alone.
func (p *Partition) routeWakes(o *owed, writes []protocol.Write) {
	for _, w := range writes {
		switch w.Kind {
		case protocol.WriteMarkWake:
			o.wakes = append(o.wakes, w)
		case protocol.WriteWake:
			if decided := p.cfg.MarksHooks.ProjectWakeDecided; decided != nil {
				decided(w)
			}
		}
	}
}

// storeOwedWakes stores o's mark wakes, each of its copies stored, and takes them off o.
func (p *Partition) storeOwedWakes(o *owed) {
	wakes := o.wakes
	o.wakes = nil
	p.storeMarkWakes(p.clock.Now(), wakes)
}

// storeMarkWakes stores wakes, decided at now, off the partition's goroutine, keyed by wake-key
// where it reads and by the process key otherwise, as an answer is (marksLoop.answerKey). A wake that
// is not stored is only logged: the session's next re-wake, within the re-wake interval, carries it.
func (p *Partition) storeMarkWakes(now time.Time, wakes []protocol.Write) {
	if len(wakes) == 0 {
		return
	}
	l := p.marks
	rewake := cmp.Or(l.cfg.RewakeInterval, protocol.RewakeInterval)
	p.runs.Go(func() {
		key := l.answerKey(p.running)
		for _, w := range wakes {
			if _, err := StoreMarkWake(p.running, p.js, key, now, rewake, w); err != nil && p.running.Err() == nil {
				p.log.Warn("a marked session's wake could not be stored; its next re-wake carries it",
					"session", w.Session, "kind", w.MarkWake.WakeKind, "lane", w.MarkWake.Lane, "error", err)
			}
		}
	})
}

// StoreMarkWake stores w, a WriteMarkWake decided at now under the re-wake interval rewake, on its
// owner's lane in ENVOY_NOTIFICATIONS through js, as a marked_mail message naming only its session
// and its oldest waiting time, under the Nats-Msg-Id of its kind keyed by key: marks.WakeID for a
// copy wake, marks.RewakeID of the interval now falls in for a re-wake, and marks.LapseWakeID over
// the presence put's revision for a lapse wake. ENVOY_NOTIFICATIONS' duplicate window merges a
// wake stored again under its id with the stored one, so a session and its lane hold one wake of
// each kind and lowest copy, and one re-wake of each interval.
func StoreMarkWake(ctx context.Context, js jetstream.JetStream, key []byte, now time.Time, rewake time.Duration, w protocol.Write) (*jetstream.PubAck, error) {
	m := w.MarkWake
	data, err := native.EncodeLaneMessage(native.LaneMessage{MarkedMail: &native.MarkedMail{Session: w.Session, OldestWaitingAt: m.OldestAt}})
	if err != nil {
		return nil, err
	}
	var id string
	switch m.WakeKind {
	case protocol.WakeRewake:
		id = marks.RewakeID(key, w.Session, m.Lane, now.UnixNano()/int64(rewake))
	case protocol.WakeLapse:
		id = marks.LapseWakeID(key, w.Session, m.Lane, w.Source.Seq, m.OldestSeq, m.PresenceRev)
	default:
		id = marks.WakeID(key, w.Session, m.Lane, w.Source.Seq, m.OldestSeq)
	}
	return js.PublishMsg(ctx, &nats.Msg{Subject: m.Lane, Header: nats.Header{native.HeaderNatsMsgID: []string{id}}, Data: data})
}
