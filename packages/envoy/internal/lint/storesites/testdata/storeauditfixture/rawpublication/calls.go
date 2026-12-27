package rawpublication

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/siterecord"
)

const subjectS = "$JS.API.STREAM.INFO.S"
const subjectT = "$JS.API.STREAM.INFO.T"

type outcome struct {
	Observed  string `json:"observed"`
	Published string `json:"published"`
	Reply     bool   `json:"reply"`
	Error     string `json:"error"`
}

func publishMessage(publish func(*nats.Msg) error, message *nats.Msg) error { return publish(message) }
func rawRequest(ctx context.Context, conn *nats.Conn, subject string, before func(), publish func(*nats.Msg) error, actual string) (out outcome) {
	out.Observed = subject
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer replies.Unsubscribe()
	message := &nats.Msg{Subject: subject, Reply: inbox}
	recorded := siterecord.Raw(ctx, conn, subject)
	if before != nil {
		before()
	}
	copied := *message
	if actual != "" {
		copied.Subject = actual
	}
	out.Published = copied.Subject
	err = publishMessage(publish, &copied)
	if err != nil {
		recorded.Returned(err)
		out.Error = err.Error()
		return out
	}
	recorded.Published()
	reply, err := replies.NextMsgWithContext(ctx)
	if reply != nil {
		recorded.Answered()
		out.Reply = true
	}
	recorded.Returned(err)
	if err != nil {
		out.Error = err.Error()
	}
	return out
}
func innerEqual(ctx context.Context, conn *nats.Conn) outcome {
	return rawRequest(ctx, conn, subjectS, nil, conn.PublishMsg, "")
}
func innerDifferent(ctx context.Context, conn *nats.Conn) outcome {
	return rawRequest(ctx, conn, subjectT, nil, conn.PublishMsg, "")
}
func outerEqual(ctx context.Context, conn *nats.Conn) (inner, outer outcome) {
	outer = rawRequest(ctx, conn, subjectS, func() { inner = innerEqual(ctx, conn) }, conn.PublishMsg, "")
	return inner, outer
}
func outerDifferent(ctx context.Context, conn *nats.Conn) (inner, outer outcome) {
	outer = rawRequest(ctx, conn, subjectS, func() { inner = innerDifferent(ctx, conn) }, conn.PublishMsg, "")
	return inner, outer
}
func innerMismatch(ctx context.Context, conn *nats.Conn) outcome {
	return rawRequest(ctx, conn, subjectT, nil, conn.PublishMsg, subjectS)
}
func outerMismatch(ctx context.Context, conn *nats.Conn) (inner, outer outcome) {
	outer = rawRequest(ctx, conn, subjectS, func() { inner = innerMismatch(ctx, conn) }, conn.PublishMsg, "")
	return inner, outer
}
func nothing(ctx context.Context, conn *nats.Conn) outcome {
	bounded, cancel := context.WithCancel(ctx)
	defer cancel()
	return rawRequest(bounded, conn, subjectS, nil, func(*nats.Msg) error { cancel(); return nil }, "")
}
func otherSubject(ctx context.Context, conn *nats.Conn) outcome {
	return rawRequest(ctx, conn, subjectS, nil, conn.PublishMsg, subjectT)
}
func copiedRetry(ctx context.Context, conn *nats.Conn) []outcome {
	publish := conn.PublishMsg
	var outcomes []outcome
	for range 2 {
		outcomes = append(outcomes, rawRequest(ctx, conn, subjectS, nil, publish, ""))
	}
	return outcomes
}
func Run(ctx context.Context, conn *nats.Conn, name string, args ...string) (any, error) {
	if len(args) != 0 {
		return nil, fmt.Errorf("raw/%s takes no arguments", name)
	}
	switch name {
	case "nested-equal":
		inner, outer := outerEqual(ctx, conn)
		return []outcome{inner, outer}, nil
	case "nested-different":
		inner, outer := outerDifferent(ctx, conn)
		return []outcome{inner, outer}, nil
	case "inner-mismatch":
		inner, outer := outerMismatch(ctx, conn)
		return []outcome{inner, outer}, nil
	case "nothing":
		return nothing(ctx, conn), nil
	case "other-subject":
		return otherSubject(ctx, conn), nil
	case "copied-retry":
		return copiedRetry(ctx, conn), nil
	default:
		return nil, fmt.Errorf("unknown raw case %q", name)
	}
}
