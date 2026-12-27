package language

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
)

type evidenceRequester interface {
	RequestWithContext(context.Context, string, []byte) (*nats.Msg, error)
}

// EvidenceLaunchSiblings launches two distinct requests and starts the second once the first is answered.
func EvidenceLaunchSiblings(conn *nats.Conn) ([]string, error) {
	answered := make(chan string)
	js, err := bus.RecordedJetStream(conn, nats.MaxWait(5*time.Second), nats.ClientTrace{
		ResponseReceived: func(subject string, _ []byte, _ nats.Header) { answered <- subject },
	})
	if err != nil {
		return nil, err
	}
	go js.StreamInfo("S")
	first := <-answered
	go js.StreamInfo("S")
	return []string{first, <-answered}, nil
}

// EvidenceInterfaceRequests sends both subject-guard operations through an interface.
func EvidenceInterfaceRequests(ctx context.Context, conn *nats.Conn) []string {
	var target evidenceRequester = conn
	var effects []string
	receiver := func() evidenceRequester { effects = append(effects, "receiver"); return target }
	argument := func() context.Context { effects = append(effects, "context"); return ctx }
	request := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	answer, err := receiver().RequestWithContext(argument(), "$JS.API.STREAM.INFO.S", []byte(`{"subjects_filter":"fixture.S"}`))
	request.Published()
	if answer != nil {
		request.Answered()
	}
	request.Returned(err)
	effects = append(effects, fmt.Sprintf("info:%t:%s", answer != nil, text(err)))
	request = siterecord.Raw(ctx, conn, "$JS.API.STREAM.MSG.GET.S")
	answer, err = target.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET.S", []byte(`{"last_by_subj":"fixture.S"}`))
	request.Published()
	if answer != nil {
		request.Answered()
	}
	request.Returned(err)
	return append(effects, fmt.Sprintf("get:%t:%s", answer != nil, text(err)))
}

// EvidenceAmbiguousRaw keeps two Raw tokens live in one generated activation.
func EvidenceAmbiguousRaw(ctx context.Context, conn *nats.Conn) []string {
	first := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	second := siterecord.Raw(ctx, conn, "$JS.API.STREAM.INFO.S")
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO.S", nil)
	second.Published()
	if answer != nil {
		second.Answered()
	}
	second.Returned(err)
	effects := []string{fmt.Sprintf("second:%t:%s", answer != nil, text(err))}
	answer, err = conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO.S", nil)
	first.Published()
	if answer != nil {
		first.Answered()
	}
	first.Returned(err)
	return append(effects, fmt.Sprintf("first:%t:%s", answer != nil, text(err)))
}
