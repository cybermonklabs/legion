//go:build unix

package delivery_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/stretchr/testify/require"
)

func TestEachPartOfAStoredDeliveryOverItsCapIsRefused(t *testing.T) {
	t.Parallel()
	base := intaketest.Delivery(delivery.GitHub, "sender", bytes.Repeat([]byte("x"), delivery.InlineLimit+1))
	base.Attempt = strings.Repeat("a", 22)
	base.Object = delivery.ObjectName(intaketest.Identity(t, base), base.Attempt)
	message, err := base.Message()
	require.NoError(t, err, "a literal 22-byte attempt must be accepted")
	require.LessOrEqual(t, len(message.Subject), 86)
	require.LessOrEqual(t, len(base.Object), 127)
	// An inline control proves the reader accepts the same literal boundary without an object store.
	inline := intaketest.Delivery(delivery.GitHub, "sender", []byte(`{}`))
	inline.Attempt = strings.Repeat("a", 22)
	control, err := inline.Message()
	require.NoError(t, err)
	_, err = delivery.Read(testnats.Context(t), control, nil)
	require.NoError(t, err)
	for _, row := range []struct{ part, value string }{
		{"token", strings.Repeat("a", 31)}, {"token", strings.Repeat("a", 33)}, {"token", strings.Repeat("A", 32)},
		{"digest", strings.Repeat("a", 63)}, {"digest", strings.Repeat("a", 65)}, {"digest", strings.Repeat("A", 64)},
		{"attempt", strings.Repeat("a", 23)},
	} {
		t.Run(row.part+"/"+row.value, func(t *testing.T) {
			d := base
			parts := strings.Split(d.Object, ".")
			switch row.part {
			case "token":
				parts[1] = row.value
			case "digest":
				d.Digest = row.value
				parts[2] = row.value
			case "attempt":
				d.Attempt = row.value
				parts[3] = row.value
			}
			d.Object = strings.Join(parts, ".")
			_, err := d.Message()
			require.ErrorContains(t, err, row.part, "writer must name the invalid part")
			msg, err := inline.Message()
			require.NoError(t, err)
			switch row.part {
			case "token":
				msg.Subject = bus.IntakeDeliverySubjects + ".github." + row.value + "." + inline.Attempt
			case "digest":
				msg.Header.Set("Envoy-Intake-Digest", row.value)
			case "attempt":
				msg.Subject = delivery.Subject(intaketest.Identity(t, inline), row.value)
			}
			_, err = delivery.Read(testnats.Context(t), msg, nil)
			require.ErrorIs(t, err, delivery.ErrUnreadable)
			require.ErrorContains(t, err, row.part, "reader must name the invalid part")
		})
	}
}

// A delivery whose stored message, its header block as nats.go sends it and its content, takes
// exactly delivery.LargestMessage gets its message, and one whose sender's id is one byte longer is
// refused with ErrMessageTooLarge: inline, where the content holds the sender's id and the body,
// and object-backed, where it holds the id alone.
func TestAMessageAboveTheLargestMessageIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body int
	}{
		{name: "inline", body: 1 << 10},
		{name: "object", body: delivery.InlineLimit + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := bytes.Repeat([]byte("x"), row.body)
			received := time.Date(2026, time.December, 18, 8, 0, 0, 123456789, time.UTC)
			// size is the stored message of the Slack delivery of body whose sender's id has id
			// bytes, or Message's refusal of it.
			size := func(id int) (int, error) {
				d := intaketest.Delivery(delivery.Slack, strings.Repeat("E", id), body)
				d.Attempt, d.Received = strings.Repeat("a", 22), received
				if d.Object != "" {
					d.Object = delivery.ObjectName(intaketest.Identity(t, d), d.Attempt)
				}
				msg, err := d.Message()
				if err != nil {
					return 0, err
				}
				n := len("NATS/1.0\r\n") + len("\r\n") + len(msg.Data)
				for name, values := range msg.Header {
					for _, value := range values {
						n += len(name) + len(": ") + len(value) + len("\r\n")
					}
				}
				return n, nil
			}
			// A sender's id with as many digits in its length as the largest one's, so each byte
			// more adds one to the message.
			const start = 1_000_000
			below, err := size(start)
			require.NoError(t, err)
			largest := start + delivery.LargestMessage - below
			at, err := size(largest)
			require.NoError(t, err, "a message of exactly the largest message is refused")
			require.Equal(t, delivery.LargestMessage, at)
			_, err = size(largest + 1)
			require.ErrorIs(t, err, delivery.ErrMessageTooLarge)
		})
	}
}

func TestJetStreamAndCodecEnforceReceiptByteLimits(t *testing.T) {
	t.Parallel()
	// Raise only the connection's payload limit so the one-byte-over message
	// reaches the real delivery stream's 1 MiB check.
	_, url := testnats.StartConfig(t, "max_payload: 2097152", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	defer conn.Close()
	intaketest.MakeStores(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	measure := func(msg *nats.Msg) (headers int) {
		headers = len("NATS/1.0\r\n\r\n")
		for key, values := range msg.Header {
			for _, value := range values {
				headers += len(key) + len(value) + len(": \r\n")
			}
		}
		return headers
	}
	for _, row := range []struct {
		name       string
		code       nats.ErrorCode
		writeError error
		readReason string
	}{
		{"headers", 10097, delivery.ErrHeaderBlock, "its headers exceed the stored header block cap"},
		{"message", 10054, delivery.ErrMessageTooLarge, "its message exceeds the stored message cap"},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := intaketest.Delivery(delivery.GitHub, "header-sender", []byte(`{}`))
			d.Hook = "1"
			if row.name == "message" {
				d = intaketest.Delivery(delivery.Slack, strings.Repeat("s", 1_000_000), []byte(`{}`))
			}
			msg, err := d.Message()
			require.NoError(t, err)
			if row.name == "headers" {
				d.Hook += strings.Repeat("1", 65_535-measure(msg))
			} else {
				d.SenderID += strings.Repeat("s", (1<<20)-measure(msg)-len(msg.Data))
			}
			msg, err = d.Message()
			require.NoError(t, err)
			headers, total := measure(msg), measure(msg)+len(msg.Data)
			over := &nats.Msg{Subject: msg.Subject, Header: cloneHeaders(msg.Header), Data: msg.Data}
			if row.name == "headers" {
				require.Equal(t, 65_535, headers)
				d.Hook += "1"
				over.Header.Set("Envoy-Intake-Hook", d.Hook)
				require.Equal(t, 65_536, measure(over))
			} else {
				require.Equal(t, 1<<20, total)
				d.SenderID += "s"
				id := bus.SenderToken(d.SenderID)
				over.Subject = "envoy.intake.deliveries.slack." + id + "." + d.Attempt
				over.Header.Set(nats.MsgIdHdr, "slack."+id)
				over.Data = []byte(strconv.Itoa(len(d.SenderID)) + ":" + d.SenderID + "{}")
				require.Equal(t, (1<<20)+1, measure(over)+len(over.Data))
			}
			_, err = js.PublishMsg(over, nats.Context(ctx))
			var refusal *nats.APIError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.code, refusal.ErrorCode)
			t.Logf("one byte over: %v; exact headers=%d message=%d", refusal, headers, total)
			ack, err := js.PublishMsg(msg, nats.Context(ctx))
			require.NoError(t, err)
			raw, err := js.GetMsg(bus.IntakeDeliveriesStream, ack.Sequence)
			require.NoError(t, err)
			got, err := delivery.Read(ctx, &nats.Msg{Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, nil)
			require.NoError(t, err)
			require.Equal(t, []byte(`{}`), got.Body)
			t.Run("write", func(t *testing.T) {
				_, err := d.Message()
				require.ErrorIs(t, err, row.writeError)
			})
			t.Run("read", func(t *testing.T) {
				_, err := delivery.Read(ctx, over, nil)
				require.ErrorIs(t, err, delivery.ErrUnreadable)
				require.ErrorContains(t, err, row.readReason)
			})
		})
	}
}
