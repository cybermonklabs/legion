package notice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

const agentMessage = "agent_message"

type wakeReport struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
	At      int64  `json:"at"`
}

func (n *Notices) publish(ctx context.Context, t *task) error {
	lanes, err := n.lanes(t)
	if err != nil {
		return err
	}
	var refused error
	for _, lane := range lanes {
		if slices.Contains(t.accepted, lane) {
			continue
		}
		if err := n.publishOn(ctx, t, lane); err != nil {
			refused = errors.Join(refused, fmt.Errorf("on %s: %w", lane, err))
			continue
		}
		t.accepted = append(t.accepted, lane)
	}
	return refused
}

func (n *Notices) lanes(t *task) ([]string, error) {
	project, isPrivate, err := n.slice.Project(t.session)
	if err != nil {
		return nil, err
	}
	if t.kind == wake && project == "" {
		return []string{bus.LegionWakeTopic}, nil
	}
	lane, err := listenerwire.ProjectWakeSubject(project, isPrivate)
	if err != nil {
		return nil, err
	}
	if t.kind == wake && !isPrivate {
		return []string{bus.LegionWakeTopic, lane}, nil
	}
	return []string{lane}, nil
}

func (n *Notices) publishOn(ctx context.Context, t *task, lane string) error {
	msg, err := message(t, lane, n.clock.Now())
	if err != nil {
		return err
	}
	ctx, cancel := n.clock.WithTimeout(ctx, requestTimeout)
	defer cancel()
	_, err = n.js.PublishMsg(ctx, msg, jetstream.WithRetryAttempts(0))
	return err
}

func message(t *task, lane string, now time.Time) (*nats.Msg, error) {
	kind, report := agentMessage, any(wakeReport{Kind: agentMessage, Session: t.session, At: now.UnixMilli()})
	messageID := t.messageID + "." + lane
	if t.kind == ready {
		messageID = t.messageID
		kind = listenerwire.DeliveryReadyKind
		report = listenerwire.DeliveryReady{Kind: kind, At: now.UnixMilli(), Path: listenerwire.DeliveryReadyPathNew, Session: t.session}
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	eventID := id.Keyed(messageID)
	envelope := contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          lane,
		DedupeKey:      messageID,
		IssuedAt:       now.UnixMilli(),
		PayloadSummary: "legion wake: " + kind + " " + t.session,
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	if err := envelope.Validate(); err != nil {
		return nil, fmt.Errorf("notice: %w", err)
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	return &nats.Msg{Subject: lane, Header: nats.Header{jetstream.MsgIDHeader: {messageID}}, Data: body}, nil
}
