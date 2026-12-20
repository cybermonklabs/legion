//go:build unix

package stores_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
)

// store stores d as one attempt of the receiver does, its body's object first where its body is
// one and then the delivery, and answers the store's refusal.
func (a account) store(t *testing.T, d delivery.Delivery) error {
	t.Helper()
	if d.Object != "" {
		if _, err := a.bodies.PutBytes(d.Object, d.Body, natsgo.Context(testnats.Context(t))); err != nil {
			return err
		}
	}
	msg, err := d.Message()
	require.NoError(t, err)
	_, err = a.js.PublishMsg(msg, natsgo.Context(testnats.Context(t)))
	return err
}

// stored is how many deliveries the delivery stream holds, and the sequence of its first.
func (a account) stored(t *testing.T) (msgs, first uint64) {
	t.Helper()
	info, err := a.js.StreamInfo(bus.IntakeDeliveriesStream)
	require.NoError(t, err)
	return info.State.Msgs, info.State.FirstSeq
}

// githubDelivery is the nth GitHub delivery a row stores, of body.
func githubDelivery(n int, body []byte) delivery.Delivery {
	d := intaketest.Delivery(delivery.GitHub, fmt.Sprintf("f1d2c3e4-0000-4000-8000-%012d", n), body)
	d.Event = "issue_comment"
	d.Hook = "example-hook"
	return d
}

// largeBody is the nth body a row stores above delivery.InlineLimit, so the receiver stores it as
// an object: a GitHub body padded by a field no mapper reads.
func largeBody(t *testing.T, n int) []byte {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(intaketest.GitHubFixture(t, "issue-comment-created.json"), &body))
	body["intake_test_padding"] = fmt.Sprintf("%d-%s", n, strings.Repeat("x", delivery.InlineLimit+64<<10))
	padded, err := json.Marshal(body)
	require.NoError(t, err)
	return padded
}

// requireFull requires err to be a full store's refusal, as NATS describes it.
func requireFull(t *testing.T, err error, description string) {
	t.Helper()
	require.Error(t, err, "the full store took the write")
	require.True(t, stores.Full(err), "the refusal %v is not a full store's", err)
	require.ErrorContains(t, err, description)
}

// requireReadBack requires that the processor reads each of stored back whole, in order, through
// its route's durable.
func (a account) requireReadBack(t *testing.T, stored []delivery.Delivery) {
	t.Helper()
	taken := intaketest.Take(t, a.js, delivery.GitHub, len(stored))
	for i, msg := range taken {
		got, err := delivery.Read(testnats.Context(t), msg, a.bodies)
		require.NoError(t, err, "read back the stored delivery %s", stored[i].SenderID)
		require.True(t, stored[i].Received.Equal(got.Received), "the received time of %s", stored[i].SenderID)
		got.Received = stored[i].Received
		require.Equal(t, stored[i], got, "the stored delivery %s read back", stored[i].SenderID)
	}
}

// A full store refuses each new delivery and drops none it stored (R3 and R4 of the intake spec):
// the delivery stream discards new deliveries at its byte limit and at its message limit, and the
// body store at its byte limit, each refusal is one stores.Full reports, and each stored delivery
// then reads back whole through its durable. stores.Full is what the receiver answers 503
// (full_store) on; the receiver's own answer is held by its rows, which need a receiver.
func TestAFullStoreRefusesWith503AndKeepsEveryStoredDelivery(t *testing.T) {
	t.Parallel()
	// small is an issue comment body of about 8 KiB (fixturetest's issue-comment-created scenario,
	// built from GitHub's recorded payload), so the byte limit's row stores a few before it is full.
	small := func(t *testing.T) []byte { return intaketest.GitHubFixture(t, "issue-comment-created.json") }
	for _, row := range []struct {
		name        string
		option      intaketest.Option
		body        func(t *testing.T, n int) []byte
		description string
	}{
		{"the delivery stream at its byte limit", intaketest.DeliveriesLimit(32 << 10), func(t *testing.T, _ int) []byte { return small(t) }, "maximum bytes exceeded"},
		{"the delivery stream at its message limit", intaketest.DeliveriesMessages(3), func(t *testing.T, _ int) []byte { return small(t) }, "maximum messages exceeded"},
		{"the body store at its byte limit", intaketest.BodiesLimit(2 << 20), largeBody, "maximum bytes exceeded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newAccount(t, row.option)
			var stored []delivery.Delivery
			var refused error
			for n := 0; refused == nil; n++ {
				require.Less(t, n, 100, "the store took 100 deliveries and is not full")
				d := githubDelivery(n, row.body(t, n))
				if refused = a.store(t, d); refused == nil {
					stored = append(stored, d)
				}
			}
			require.NotEmpty(t, stored, "the store refused its first delivery")
			requireFull(t, refused, row.description)
			requireFull(t, a.store(t, githubDelivery(1000, row.body(t, 1000))), row.description)
			msgs, first := a.stored(t)
			require.Equal(t, uint64(len(stored)), msgs, "the deliveries the full stream holds")
			require.Equal(t, uint64(1), first, "the full stream dropped its oldest delivery")
			a.requireReadBack(t, stored)
		})
	}

	t.Run("control: a refusal for another reason is no full store's", func(t *testing.T) {
		t.Parallel()
		a := newAccount(t, onStore(bus.IntakeDeliveriesStream, func(s *stores.Store) { s.Stream.MaxMsgSize = 64 << 10 }))
		err := a.store(t, githubDelivery(0, bytes.Repeat([]byte("a"), 100<<10)))
		require.ErrorContains(t, err, "message size exceeds maximum allowed", "the stream took a delivery above its largest message")
		require.False(t, stores.Full(err), "the refusal of a delivery above the largest message %v is a full store's", err)
		msgs, _ := a.stored(t)
		require.Zero(t, msgs, "the stream stored the delivery it refused")
		require.False(t, stores.Full(natsgo.ErrConnectionClosed), "a closed connection is a full store")
		require.False(t, stores.Full(nil), "no error is a full store's")
	})
}
