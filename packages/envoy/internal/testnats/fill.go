//go:build unix

package testnats

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	messageNotStored natsgo.ErrorCode = 10077
	maxBytesExceeded                  = "maximum bytes exceeded"
)

func FillStream(t *testing.T, js natsgo.JetStreamContext, stream, subject string) {
	t.Helper()
	ctx := testwait.Context(t)
	read := func() *natsgo.StreamInfo {
		t.Helper()
		info, err := js.StreamInfo(stream, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("read stream %s: %v", stream, err)
		}
		return info
	}
	limit := read().Config.MaxBytes
	if limit <= 0 {
		t.Fatalf("stream %s has no byte limit, so a fill of it never ends", stream)
	}
	state := func() natsgo.StreamState {
		t.Helper()
		return read().State
	}
	room := func() int64 {
		t.Helper()
		return limit - int64(state().Bytes)
	}
	full := func(message string, err error) bool {
		t.Helper()
		var answer natsgo.JetStreamError
		if !errors.As(err, &answer) || answer.APIError() == nil ||
			answer.APIError().ErrorCode != messageNotStored || answer.APIError().Description != maxBytesExceeded {
			t.Fatalf("%s into stream %s: %v, want it stored or refused at the stream's byte limit", message, stream, err)
		}
		return true
	}
	sent := 0
	tiny := func() (*natsgo.PubAck, error) {
		sent++
		return js.Publish(fmt.Sprintf("%s.tiny.%04d", subject, sent), []byte("x"), natsgo.Context(ctx))
	}

	size := testwait.Until(t, fmt.Sprintf("a one-byte fill message that stream %s stored alone, to measure", stream), func() (int64, bool) {
		before := state()
		ack, err := tiny()
		if err != nil {
			full("the one-byte fill message to measure", err)
			return 0, false
		}
		after := state()
		alone := ack.Sequence == before.LastSeq+1 && after.LastSeq == ack.Sequence && after.Msgs == before.Msgs+1
		return int64(after.Bytes) - int64(before.Bytes), alone
	})
	if size <= 0 {
		t.Fatalf("stream %s stored a one-byte message alone and its count grew by %d bytes", stream, size)
	}

	kibibyte := bytes.Repeat([]byte("x"), 1<<10)
	before := room()
	for n := 0; ; n++ {
		if int64(n)<<10 > before {
			t.Fatalf("stream %s stored %d messages of a kibibyte with room for %d bytes", stream, n, before)
		}
		_, err := js.Publish(fmt.Sprintf("%s.%d", subject, n), kibibyte, natsgo.Context(ctx))
		if err == nil {
			continue
		}
		full(fmt.Sprintf("kibibyte fill message %d", n), err)
		break
	}

	left := room()
	for stored := 0; ; stored++ {
		if int64(stored)*size > left {
			t.Fatalf("stream %s stored %d one-byte messages of %d bytes after the kibibytes, with room for %d bytes", stream, stored, size, left)
		}
		err := testwait.Until(t, fmt.Sprintf("a one-byte fill message stored, or stream %s too full to store one (%d bytes)", stream, size),
			func() (error, bool) {
				_, err := tiny()
				return err, err == nil || full("a one-byte fill message", err) && room() < size
			})
		if err != nil {
			return
		}
	}
}

// FillSubjectSpace stores one message on each of more subjects, each prefix and a number, than
// nats-server's LoadNextMsg skips storage blocks for on a filter with a wildcard (wcMaxSizeToCheck,
// 64 * 1024).
func FillSubjectSpace(t *testing.T, js natsgo.JetStreamContext, prefix string) {
	t.Helper()
	const count, batch = 64*1024 + 1, 2000
	ctx := testwait.Context(t)
	for from := 0; from < count; from += batch {
		acks := make([]natsgo.PubAckFuture, 0, batch)
		for i := from; i < min(from+batch, count); i++ {
			ack, err := js.PublishAsync(fmt.Sprintf("%s%d", prefix, i), []byte("{}"))
			if err != nil {
				t.Fatalf("store message %d of %d under %s: %v", i, count, prefix, err)
			}
			acks = append(acks, ack)
		}
		for _, ack := range acks {
			select {
			case <-ack.Ok():
			case err := <-ack.Err():
				t.Fatalf("store a message on %s: %v", ack.Msg().Subject, err)
			case <-ctx.Done():
				t.Fatalf("store %d messages under %s: %v", count, prefix, ctx.Err())
			}
		}
	}
}
