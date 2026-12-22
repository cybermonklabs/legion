//go:build natslive

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A send of a write of a pass that stored nothing is told from one whose answer was lost
// (storedNothing): partition 0's writer discards the pass after the first with the owner running,
// and stops the owner at the second, which may have stored. Each error is the one a real server
// draws from the publish every write of a pass makes (bus.Client.PublishIfLastSubjectSequence,
// under fencedWrite): a write on a subject no stream captures, one nats.go refused while it
// reconnected the connection, with no reconnect buffer, and one stored whose answer the proxy
// dropped. A copy's own send does not meet the first in the store's rig: fan-out reaches
// ENVOY_CONTROL across an import, and where no stream captures the pass subject the server leaves
// a send there unanswered rather than answering that nothing responds.
func TestASendThatStoredNothingIsToldFromOneWhoseAnswerWasLost(t *testing.T) {
	const stream, subject = "STORED", "stored.write"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{"stored.>"}}); err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	connect := func(t *testing.T, url string, opts ...natsgo.Option) *bus.Client {
		conn := testnats.Connect(t, url, opts...)
		t.Cleanup(conn.Close)
		return &bus.Client{Conn: conn}
	}
	for _, row := range []struct {
		name string
		// send makes the write and answers its error, which refusal names.
		send    func(t *testing.T) error
		refusal error
		stored  bool
	}{
		{
			name: "a subject no stream captures",
			send: func(t *testing.T) error {
				_, err := connect(t, url).PublishIfLastSubjectSequence(testnats.Context(t), "NONE", bus.SubjectWrite{Subject: "captured.by.none", Data: []byte("{}")}, "captured.by.none", 0)
				return err
			},
			refusal: bus.ErrNoStreamResponder,
		},
		{
			name: "a send nats.go refused while it reconnected",
			send: func(t *testing.T) error {
				proxy := testnats.StartProxy(t, url)
				client := connect(t, proxy.URL(), reconnectsWithNoBuffer)
				proxy.Cut()
				testwait.Until(t, "the connection to drop", func() (natsgo.Status, bool) {
					status := client.Conn.Status()
					return status, status != natsgo.CONNECTED
				})
				_, err := client.PublishIfLastSubjectSequence(testnats.Context(t), stream, bus.SubjectWrite{Subject: subject, Data: []byte("{}")}, subject, 0)
				return err
			},
			refusal: bus.ErrReconnecting,
		},
		{
			name: "a stored write whose answer was lost",
			send: func(t *testing.T) error {
				proxy := testnats.StartProxy(t, url)
				proxy.LoseAnswers(subject, "", 1, 0)
				ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
				defer cancel()
				_, err := connect(t, proxy.URL()).PublishIfLastSubjectSequence(ctx, stream, bus.SubjectWrite{Subject: subject, Data: []byte("{}")}, subject, 0)
				return err
			},
			refusal: bus.ErrUnacknowledged,
			stored:  true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := row.send(t)
			if !errors.Is(err, row.refusal) {
				t.Fatalf("the send answered %v, want %v", err, row.refusal)
			}
			if got := storedNothing(err); got == row.stored {
				t.Fatalf("storedNothing(%v) = %t, want %t", err, got, !row.stored)
			}
		})
	}
}

// reconnectsWithNoBuffer has nats.go reconnect a connection testnats.Connect makes with none, and
// keep no reconnect buffer, as a deployment's storage connection does (bus.Connect).
func reconnectsWithNoBuffer(o *natsgo.Options) error {
	o.AllowReconnect, o.MaxReconnect, o.ReconnectBufSize = true, -1, -1
	return nil
}
