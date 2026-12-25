package storedreads

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type nextRead struct {
	Seq     uint64 `json:"seq"`
	NextFor string `json:"next_by_subj"` // want `json tag "next_by_subj" names a stored-message read by subject`
}

type lastRead struct {
	Seq     uint64 `json:"seq"`
	LastFor string `json:"last_by_subj"`
}

type sequenceRead struct {
	Seq      uint64 `json:"seq"`
	NoHeader bool   `json:"no_hdr"`
}

type timedRead struct {
	StartTime string `json:"start_time,omitempty"` // want `json tag "start_time" names a stored-message read by start_time`
}

type timedConsumer struct {
	OptStartTime string `json:"opt_start_time,omitempty"`
}

type timedNextRead struct {
	StartTime string `json:"start_time"`   // want `json tag "start_time" names a stored-message read by start_time`
	NextFor   string `json:"next_by_subj"` // want `json tag "next_by_subj" names a stored-message read by subject`
}

func nextKey(subject string) map[string]any {
	return map[string]any{"seq": 1, "next_by_subj": subject} // want `string holding "next_by_subj" names a stored-message read by subject`
}

func lastKey(subject string) map[string]any {
	return map[string]any{"seq": 1, "last_by_subj": subject}
}

const rawNext = `{"seq":1,"next_by_subj":"notifications.>"}` // want `string holding "next_by_subj" names a stored-message read by subject`

const rawLast = `{"seq":1,"last_by_subj":"notifications.>"}`

const rawTimedNext = `{"start_time":"2026-12-24T00:00:00Z","next_by_subj":"notifications.>"}` // want `string holding "next_by_subj" names a stored-message read by subject` `string holding "start_time" names a stored-message read by start_time`

const rawSequence = `{"seq":1,"no_hdr":true}`

func nextFormat(seq uint64, subject string) string {
	return fmt.Sprintf(`{"seq":%d,"next_by_subj":%q}`, seq, subject) // want `string holding "next_by_subj" names a stored-message read by subject`
}

func scoreLine(pid, start int) string {
	return fmt.Sprintf("score failed pid=%d start_time=%d", pid, start)
}

func subjectGet(ctx context.Context, stream jetstream.Stream, seq uint64, subject string) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(subject)) // want `jetstream.WithGetMsgSubject names a stored-message read by subject`
}

func sequenceGet(ctx context.Context, stream jetstream.Stream, seq uint64) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, seq)
}

func lastGet(ctx context.Context, stream jetstream.Stream, subject string) (*jetstream.RawStreamMsg, error) {
	return stream.GetLastMsgForSubject(ctx, subject)
}

var subjectOption = jetstream.WithGetMsgSubject // want `jetstream.WithGetMsgSubject names a stored-message read by subject`

func legacyNext(js nats.JetStreamContext, subject string) (*nats.RawStreamMsg, error) {
	return js.GetMsg("ENVOY_NOTIFICATIONS", 1, nats.DirectGetNext(subject)) // want `nats.DirectGetNext names a stored-message read by subject`
}

func legacyDirect(js nats.JetStreamContext) (*nats.RawStreamMsg, error) {
	return js.GetMsg("ENVOY_NOTIFICATIONS", 1, nats.DirectGet())
}

func WithGetMsgSubject(subject string) string { return subject }

func namesake(subject string) string { return WithGetMsgSubject(subject) }

type Client struct{}

func (c *Client) NextStoredMessageAbove(floor uint64, subject string) any {
	return struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"` // want `json tag "next_by_subj" names a stored-message read by subject`
	}{floor + 1, subject}
}

func readAbove(ctx context.Context, stream jetstream.Stream, after uint64, filter string) (*jetstream.RawStreamMsg, error) {
	return stream.GetMsg(ctx, after+1, jetstream.WithGetMsgSubject(filter)) // want `jetstream.WithGetMsgSubject names a stored-message read by subject`
}

func unflooredNext(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.NextStoredMessage(ctx, "notifications.>", 1) // want `bus .\*Client.\.NextStoredMessage reads with no floor`
}

func unflooredFloor(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.ReadFloor(ctx, time.Time{}) // want `bus .\*Client.\.ReadFloor reads with no floor`
}

func flooredNext(ctx context.Context, c *bus.Client) ([]byte, error) {
	return c.NextStoredMessageAbove(ctx, 1, "notifications.>", time.Time{})
}
