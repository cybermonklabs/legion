package scan

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (p *Partition) wake(ctx context.Context, o *owed) error {
	if len(o.wakes) == 0 {
		return nil
	}
	kind, topic := wakeOf(o.src.Subject)
	for _, w := range o.wakes {
		for _, project := range w.Projects {
			if err := p.sendWake(ctx, w.Session, project, kind, topic, w.Source); err != nil {
				if stop := p.stopped(ctx); stop != nil {
					return stop
				}
				p.log.Info("a wake was not stored; the owner keeps it in the session's wake key and sends it again", "session", w.Session, "project", project, "seq", w.Source.Seq, "error", err)
				p.oweWake(w.Session, project, kind, w.Source)
			}
		}
	}
	o.wakes = nil
	return nil
}

func (p *Partition) oweWake(session, project string, kind listenerwire.FanoutWakeKind, source protocol.Position) {
	if !slices.Contains(p.cfg.Authority.Projects, project) {
		p.log.Warn("a wake for a project outside the owner's projects is not kept", "session", session, "project", project, "seq", source.Seq)
		return
	}
	w, ok := p.wakes[session]
	if !ok || len(w.Wakes) == 0 {
		w = listenerwire.FanoutWake{Session: session, SourceStreamID: source.StreamID, Unknown: w.Unknown}
	}
	i, found := slices.BinarySearchFunc(w.Wakes, project, func(e listenerwire.FanoutOwedWake, project string) int { return cmp.Compare(e.Project, project) })
	if found {
		return
	}
	w.Wakes = slices.Insert(slices.Clone(w.Wakes), i, listenerwire.FanoutOwedWake{Project: project, Kind: kind, SourceSeq: source.Seq})
	if len(p.wakes) == 0 {
		p.wakeAt = p.clock.Now().Add(p.retryEvery())
	}
	p.setWakes(session, w)
}

func (p *Partition) setWakes(session string, w listenerwire.FanoutWake) {
	if len(w.Wakes) == 0 {
		delete(p.wakes, session)
		return
	}
	if p.wakes == nil {
		p.wakes = map[string]listenerwire.FanoutWake{}
	}
	p.wakes[session] = w
}

func (p *Partition) sendWakesIfDue(ctx context.Context, now time.Time) error {
	if len(p.wakes) == 0 || now.Before(p.wakeAt) {
		return nil
	}
	p.wakeAt = now.Add(p.retryEvery())
	for _, session := range slices.Sorted(maps.Keys(p.wakes)) {
		w := p.wakes[session]
		kept := w.Wakes[:0:0]
		for _, e := range w.Wakes {
			topic, err := p.wakeTopic(ctx, w.SourceStreamID, e)
			if err == nil {
				err = p.sendWake(ctx, session, e.Project, e.Kind, topic, protocol.Position{StreamID: w.SourceStreamID, Seq: e.SourceSeq})
			}
			if err != nil {
				if stop := p.stopped(ctx); stop != nil {
					return stop
				}
				p.log.Info("an owed wake was not stored; the owner sends it again", "session", session, "project", e.Project, "seq", e.SourceSeq, "error", err)
				kept = append(kept, e)
			}
		}
		if len(kept) != len(w.Wakes) {
			w.Wakes = kept
			p.setWakes(session, w)
		}
	}
	return nil
}

func (p *Partition) wakeTopic(ctx context.Context, streamID string, e listenerwire.FanoutOwedWake) (string, error) {
	if streamID != p.identity {
		return "", nil
	}
	msg, err := p.client.MessageAt(ctx, bus.Stream, e.SourceSeq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return "", nil
	case err != nil:
		return "", err
	}
	_, topic := wakeOf(msg.Subject)
	return topic, nil
}

func wakeOf(subject string) (listenerwire.FanoutWakeKind, string) {
	cls := protocol.Classify(subject)
	switch {
	case cls.Session == "":
		return listenerwire.FanoutWakeKindFollowedTopic, subject
	case cls.Project == "":
		return listenerwire.FanoutWakeKindAgentMessage, ""
	}
	return listenerwire.FanoutWakeKindAgentMessage, subject
}

func (p *Partition) sendWake(ctx context.Context, session, project string, kind listenerwire.FanoutWakeKind, topic string, source protocol.Position) error {
	visibility, err := p.cfg.Visibility.Visibility(ctx, project)
	if err != nil {
		return fmt.Errorf("read the visibility of %s: %w", project, err)
	}
	subject, err := listenerwire.ProjectWakeSubject(project, visibility.Visibility != native.ProjectVisibilityPublic)
	if err != nil {
		return err
	}
	id := wakeID(session, project, source)
	report := listenerwire.WakeReport{Kind: string(kind), Session: session, Topic: topic, At: p.clock.Now().UnixMilli(), Service: listenerwire.FanoutReadinessService}
	payload, err := json.Marshal(report)
	if err != nil {
		return err
	}
	item := listenerwire.Envelope{
		EventID: id, Source: listenerwire.FanoutReadinessService, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: report.At, PayloadSummary: "legion wake: " + string(kind) + " " + session, Payload: string(payload), TraceID: id,
	}
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	ack, err := p.client.StoreMessage(ctx, bus.Stream, bus.SubjectWrite{Subject: subject, Data: data}, bus.PublicationID(id))
	if err != nil {
		if !errors.Is(err, bus.ErrUnacknowledged) {
			p.cfg.WakesRefused.Inc()
		}
		return err
	}
	if !ack.Duplicate {
		return nil
	}
	stored, err := p.client.MessageAt(ctx, bus.Stream, ack.Sequence)
	if err != nil {
		return fmt.Errorf("read the wake %s's duplicate at %d: %w", id, ack.Sequence, err)
	}
	if !ownWake(stored, subject, id, report) {
		return fmt.Errorf("the wake %s's duplicate at %d on %s is not this wake", id, ack.Sequence, stored.Subject)
	}
	return nil
}

func ownWake(stored bus.SubjectMessage, subject, id string, report listenerwire.WakeReport) bool {
	if stored.Subject != subject || len(stored.Header[jetstream.MsgIDHeader]) != 1 || stored.Header[jetstream.MsgIDHeader][0] != id {
		return false
	}
	var item listenerwire.Envelope
	var got listenerwire.WakeReport
	if json.Unmarshal(stored.Data, &item) != nil || item.EventID != id || json.Unmarshal([]byte(item.Payload), &got) != nil {
		return false
	}
	return got.Kind == report.Kind && got.Session == report.Session && got.Service == report.Service
}

func wakeID(session, project string, source protocol.Position) string {
	sum := sha256.Sum256([]byte("envoy-fanout wake\x00" + session + "\x00" + project + "\x00" + source.StreamID + "\x00" + strconv.FormatUint(source.Seq, 10)))
	return hex.EncodeToString(sum[:16])
}
