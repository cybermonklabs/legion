package logread

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	pullExpiry    = 30 * time.Second
	pullHeartbeat = time.Second
	pullReplyRoom = 64
)

type pull struct {
	sub     *nats.Subscription
	replies chan *nats.Msg
	left    int
}

type pullRequest struct {
	Batch     int           `json:"batch"`
	MaxBytes  int           `json:"max_bytes"`
	Expires   time.Duration `json:"expires"`
	Heartbeat time.Duration `json:"idle_heartbeat"`
}

func (r *Reader) pullSize() int { return min(r.window, pullBatchMessages) }

func (r *Reader) startPull() error {
	size := r.pullSize()
	request, err := json.Marshal(pullRequest{Batch: size, MaxBytes: pullBatchBytes, Expires: pullExpiry, Heartbeat: pullHeartbeat})
	if err != nil {
		return err
	}
	conn := r.js.Conn()
	r.beforePull = conn.LastError()
	inbox, replies := conn.NewInbox(), make(chan *nats.Msg, size+pullReplyRoom)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return err
	}
	r.pull = &pull{sub: sub, replies: replies, left: size}
	return conn.PublishRequest(r.api("CONSUMER.MSG.NEXT."+r.stream+"."+r.consumer), inbox, request)
}

func (r *Reader) endBatch() {
	if r.pull != nil {
		_ = r.pull.sub.Unsubscribe()
		r.pull = nil
	}
}

func (r *Reader) receive(ctx context.Context) error {
	silent := time.NewTimer(2 * pullHeartbeat)
	defer silent.Stop()
	var msg *nats.Msg
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.ctx.Done():
		return ErrClosed
	case <-silent.C:
		return jetstream.ErrNoHeartbeat
	case msg = <-r.pull.replies:
	}
	if msg.Reply == "" {
		return r.status(msg)
	}
	m, accepted, err := r.accept(stored{msg})
	if err != nil || !accepted {
		return err
	}
	r.pending, r.passed = m, max(r.passed, m.Seq-1)
	if r.pull.left--; r.pull.left == 0 {
		r.endBatch()
	}
	return nil
}

func (r *Reader) status(msg *nats.Msg) error {
	status, description := msg.Header.Get("Status"), strings.ToLower(msg.Header.Get("Description"))
	if status == "100" {
		return r.heartbeat(msg.Header)
	}
	r.endBatch()
	switch {
	case status == "404", status == "408", strings.Contains(description, "exceeds maxbytes"):
		return nil
	case strings.Contains(description, "batch completed"):
		return jetstream.ErrBatchCompleted
	case status == "503":
		return nats.ErrNoResponders
	case strings.Contains(description, "leadership change"):
		return jetstream.ErrConsumerLeadershipChanged
	case strings.Contains(description, "consumer deleted"):
		return jetstream.ErrConsumerDeleted
	case strings.Contains(description, "server shutdown"):
		return jetstream.ErrServerShutdown
	}
	return fmt.Errorf("log pull of %s on %s refused: %s %s", r.consumer, r.stream, status, description)
}

func (r *Reader) heartbeat(header nats.Header) error {
	delivery, err := strconv.ParseUint(header.Get("Nats-Last-Consumer"), 10, 64)
	if err != nil {
		return fmt.Errorf("log pull heartbeat of %s on %s: %w", r.consumer, r.stream, err)
	}
	passed, err := strconv.ParseUint(header.Get("Nats-Last-Stream"), 10, 64)
	switch {
	case err != nil:
		return fmt.Errorf("log pull heartbeat of %s on %s: %w", r.consumer, r.stream, err)
	case r.durable && delivery < r.deliverySeq:
		return ErrSetBack
	case passed >= r.next && r.jumps(passed):
		return errDeliveryOrder
	}
	r.passed = max(r.passed, passed)
	return nil
}

type stored struct{ msg *nats.Msg }

func (s stored) Metadata() (*jetstream.MsgMetadata, error) {
	meta, err := s.msg.Metadata()
	if err != nil {
		return nil, err
	}
	return &jetstream.MsgMetadata{
		Sequence:     jetstream.SequencePair{Consumer: meta.Sequence.Consumer, Stream: meta.Sequence.Stream},
		NumDelivered: meta.NumDelivered, NumPending: meta.NumPending, Timestamp: meta.Timestamp,
		Stream: meta.Stream, Consumer: meta.Consumer, Domain: meta.Domain,
	}, nil
}

func (s stored) Headers() nats.Header { return s.msg.Header }

func (s stored) Data() []byte { return s.msg.Data }

func (s stored) Subject() string { return s.msg.Subject }
