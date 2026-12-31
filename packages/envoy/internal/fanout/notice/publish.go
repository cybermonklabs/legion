package notice

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
	project, isPrivate, err := n.slice.Project(t.session)
	if err != nil {
		return err
	}
	lane, err := listenerwire.ProjectWakeSubject(project, isPrivate)
	if err != nil {
		return err
	}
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
	if t.kind == ready {
		kind = listenerwire.DeliveryReadyKind
		report = listenerwire.DeliveryReady{Kind: kind, At: now.UnixMilli(), Path: listenerwire.DeliveryReadyPathNew, Session: t.session}
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	eventID := id.Keyed(t.messageID)
	envelope := contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          lane,
		DedupeKey:      t.messageID,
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
	return &nats.Msg{Subject: lane, Header: nats.Header{jetstream.MsgIDHeader: {t.messageID}}, Data: body}, nil
}
