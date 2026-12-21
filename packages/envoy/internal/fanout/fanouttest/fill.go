//go:build unix

package fanouttest

import (
	"encoding/json"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailboxRoom is the bytes ENVOY_MAILBOXES stores before its byte limit refuses a message, read
// at its leader as the operators ops: its byte limit less the stored size of every message it
// holds, as the server counts each. It fails t where the stream has no byte limit.
func MailboxRoom(t testing.TB, ops Operators) int64 {
	t.Helper()
	var info struct {
		Config struct {
			MaxBytes int64 `json:"max_bytes"`
		} `json:"config"`
		State struct {
			Bytes int64 `json:"bytes"`
		} `json:"state"`
	}
	apiAnswer(t, ops.Conn(native.MailboxStream), "$JS.API.STREAM.INFO."+native.MailboxStream, nil, &info)
	if info.Config.MaxBytes <= 0 {
		t.Fatalf("%s has no byte limit", native.MailboxStream)
	}
	return info.Config.MaxBytes - info.State.Bytes
}

// RefusedWrites is how many writes of a source records name as refused, the Info record a
// partition's owner logs when a write of a source it decided is refused and the source waits
// unsettled (scan.Partition, in both arms).
func RefusedWrites(records []slog.Record) int {
	n := 0
	for _, record := range records {
		if strings.HasPrefix(record.Message, "a write of a source was refused") {
			n++
		}
	}
	return n
}

// SmallestFiller is the stored size of the smallest filler message on subject, one with no header
// and no body: nats-server's file store keeps such a message in 30 bytes and its subject.
func SmallestFiller(subject string) int64 {
	return int64(30 + len(subject))
}

// FillMailboxesTo stores filler on subject as writer, as other writers' messages fill
// ENVOY_MAILBOXES, until the stream's room (MailboxRoom) is exactly room: each filler message but
// the last leaves at least SmallestFiller above room, and the last takes what is left. It fails t
// where the room is less than room, or above it by less than SmallestFiller.
func FillMailboxesTo(t testing.TB, ops Operators, writer jetstream.JetStream, subject string, room int64) {
	t.Helper()
	overhead := SmallestFiller(subject)
	for {
		excess := MailboxRoom(t, ops) - room
		if excess == 0 {
			return
		}
		if excess < overhead {
			t.Fatalf("%s has room for %d bytes, %d from the %d it is to be filled to, which no filler message on %s takes exactly", native.MailboxStream, excess+room, excess, room, subject)
		}
		body := excess - overhead
		if body > 1<<10 {
			body = min(1<<10, excess-2*overhead)
		}
		ack, err := writer.Publish(testnats.Context(t), subject, make([]byte, body))
		if err != nil {
			t.Fatalf("store filler on %s with %d bytes of room above %d: %v", subject, excess, room, err)
		}
		if ack.Stream != native.MailboxStream {
			t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, native.MailboxStream)
		}
	}
}

// contextRecordsFiller is the room FillContextRecords gives envoy_context_records' stream above
// the bytes it holds, which its filler then takes.
const contextRecordsFiller = 4 << 10

// FillContextRecords fills envoy_context_records' stream as the operators ops, as other writers'
// records fill the bucket up to its byte limit: it gives the stream a byte limit
// contextRecordsFiller above the bytes it holds, and stores filler under keys no context reads, of
// 1 KiB, then 64 B, then 1 B, each until the limit refuses one, so the stream has room for no head.
// It returns the raise of the stream's byte limit to twice that limit, after which the stream takes
// the bucket's writes again, which the test calls once.
func FillContextRecords(t testing.TB, ops Operators) (raise func()) {
	t.Helper()
	js := ops.JetStream(store.ContextRecordsStream)
	stream := func() *jetstream.StreamInfo {
		t.Helper()
		s, err := js.Stream(testnats.Context(t), store.ContextRecordsStream)
		if err != nil {
			t.Fatalf("read %s: %v", store.ContextRecordsStream, err)
		}
		return s.CachedInfo()
	}
	limit := func(cfg jetstream.StreamConfig, maxBytes int64) {
		t.Helper()
		cfg.MaxBytes = maxBytes
		if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
			t.Fatalf("give %s the byte limit %d: %v", store.ContextRecordsStream, maxBytes, err)
		}
	}
	info := stream()
	limit(info.Config, int64(info.State.Bytes)+contextRecordsFiller)
	n := 0
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			subject := "$KV." + native.ContextRecordsBucket + ".filler." + strconv.Itoa(n)
			n++
			ack, err := js.Publish(testnats.Context(t), subject, make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, store.ContextRecordsStream)
				}
				break
			}
			if ack.Stream != store.ContextRecordsStream {
				t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, store.ContextRecordsStream)
			}
		}
	}
	return func() {
		t.Helper()
		info := stream()
		limit(info.Config, 2*info.Config.MaxBytes)
	}
}

// requestInfo is the header nats-server adds to a message that crosses into another account
// through a service import (ClientInfoHdr): it counts the header against the stream's byte limit
// and its message size limit, and removes it before it stores the message.
const requestInfo = "Nats-Request-Info"

// RequestInfoBound is the most bytes the server adds to the header block of a message conn
// publishes on subject, a subject of the store account that holds stream, and the bytes it added
// to a probe: the probe's header block grows by its Nats-Request-Info line, "Nats-Request-Info: ",
// the header's value and a CRLF, and a probe with no header also takes the block's first line and
// last CRLF. It reads the probe, which conn publishes on subject with header (nil for none), as
// the operator of that account receives it, and fails t where the server added any other header.
// For an import that shares no details the value is nats-server's ClientInfo of the publishing
// account, the service of a chained import and the connection's round-trip time (getClientInfo,
// processServiceImport); of these only the round-trip time differs from one message of the
// connection to the next, so the bound takes it at the longest integer of nanoseconds. A probe
// the server adds no header to is a publish within the account: both are 0.
func RequestInfoBound(t testing.TB, ops Operators, stream string, conn *natsgo.Conn, subject string, header natsgo.Header) (bound, probe int64) {
	t.Helper()
	sub, err := ops.Conn(stream).SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s as the operator of %s: %v", subject, stream, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := ops.Conn(stream).Flush(); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	if err := conn.PublishMsg(&natsgo.Msg{Subject: subject, Header: header, Data: []byte("probe")}); err != nil {
		t.Fatalf("publish the probe on %s: %v", subject, err)
	}
	got, err := sub.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("receive the probe on %s: %v", subject, err)
	}
	for key, values := range got.Header {
		if key != requestInfo && !slices.Equal(values, header.Values(key)) {
			t.Fatalf("the server added %s: %q to the probe on %s, which RequestInfoBound does not bound", key, values, subject)
		}
	}
	value := got.Header.Get(requestInfo)
	if value == "" {
		return 0, 0
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &fields); err != nil {
		t.Fatalf("decode the probe's %s %q: %v", requestInfo, value, err)
	}
	const rttField = `,"rtt":`
	longest := len(value) + len(rttField) + len(strconv.FormatInt(math.MaxInt64, 10))
	for key, raw := range fields {
		switch key {
		case "acc", "svc":
		case "rtt":
			longest -= len(rttField) + len(raw)
		default:
			t.Fatalf("the probe's %s %q holds %s, a field RequestInfoBound does not bound", requestInfo, value, key)
		}
	}
	line := func(n int) int64 { return int64(len(requestInfo+": ") + n + len("\r\n")) }
	bound, probe = line(longest), line(len(value))
	if len(header) == 0 {
		block := int64(len("NATS/1.0\r\n") + len("\r\n"))
		bound, probe = bound+block, probe+block
	}
	return bound, probe
}
