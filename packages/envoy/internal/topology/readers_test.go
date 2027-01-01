package topology_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestApplyReadersLeavesTheStreamsConfigurationUntouched(t *testing.T) {
	h := startHub(t)
	apply := func(readers []topology.FixedReader) ([]reconcile.Change, []string, error) {
		return reconcile.ApplyReaders(testwait.Context(t), h.api, readers)
	}
	_, err := h.admin.AddStream(&nats.StreamConfig{Name: "FIXED", Subjects: []string{"fixture.>"}, Replicas: 3, Storage: nats.FileStorage, MaxMsgs: 200, Metadata: map[string]string{"fixture": "keep"}})
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.admin, "FIXED", 3)
	config := func() []byte {
		t.Helper()
		answer, err := h.api.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO.FIXED", nil)
		require.NoError(t, err)
		var body struct {
			Config json.RawMessage `json:"config"`
		}
		require.NoError(t, json.Unmarshal(answer.Data, &body))
		return body.Config
	}
	before := config()
	readers := []topology.FixedReader{{Stream: "FIXED", Consumer: topology.Consumer{Config: nats.ConsumerConfig{Durable: "fixed", AckPolicy: nats.AckNonePolicy, DeliverPolicy: nats.DeliverAllPolicy, ReplayPolicy: nats.ReplayInstantPolicy}}}}
	differences, err := reconcile.CheckReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Difference{{Stream: "FIXED", Consumer: "fixed"}}, differences)
	changes, absent, err := apply(readers)
	require.NoError(t, err)
	require.Empty(t, absent)
	require.Equal(t, []reconcile.Change{{Stream: "FIXED", Consumer: "fixed"}}, changes)
	require.Equal(t, before, config())
	differences, err = reconcile.CheckReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Empty(t, differences)
	for range 3 {
		_, err := h.admin.Publish("fixture.selected", nil, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
	}
	reads, err := h.admin.PullSubscribe("", "fixed", nats.Bind("FIXED", "fixed"))
	require.NoError(t, err)
	_, err = reads.Fetch(2, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	place := func() uint64 {
		t.Helper()
		info, err := h.admin.ConsumerInfo("FIXED", "fixed", nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		return info.Delivered.Stream
	}
	testwait.Eventually(t, "the reader's leader to store the two deliveries", func() bool { return place() == 2 })
	changes, _, err = apply(readers)
	require.NoError(t, err)
	require.Empty(t, changes)
	require.EqualValues(t, 2, place(), "the last number that the reader delivered")
	readers[0].Consumer.Config.FilterSubject = "fixture.selected"
	changes, _, err = apply(readers)
	require.NoError(t, err)
	require.EqualValues(t, 2, place(), "the last number that the reader delivered")
	require.Equal(t, []reconcile.Change{{Stream: "FIXED", Consumer: "fixed", Field: "filter_subject", From: `""`, To: `"fixture.selected"`}}, changes)
	info, err := h.admin.ConsumerInfo("FIXED", "fixed", nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "fixture.selected", info.Config.FilterSubject)
	readers[0].Consumer.Config.AckPolicy = nats.AckExplicitPolicy
	_, _, err = apply(readers)
	var refusal *reconcile.Refusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, before, config())
}

func TestReadersOfAStreamTheHubLacks(t *testing.T) {
	h := startHub(t)
	reader := func(durable string) topology.FixedReader {
		return topology.FixedReader{Stream: "MISSING", Consumer: topology.Consumer{Config: nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckNonePolicy}}}
	}
	readers := []topology.FixedReader{reader("one"), reader("two")}
	changes, absent, err := reconcile.ApplyReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Empty(t, changes)
	require.Equal(t, []string{"MISSING"}, absent)
	differences, err := reconcile.CheckReaders(testwait.Context(t), h.api, readers)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Difference{{Stream: "MISSING", Consumer: "one"}, {Stream: "MISSING", Consumer: "two"}}, differences)
	_, err = h.admin.StreamInfo("MISSING", nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
}

func TestOnlyRefusals(t *testing.T) {
	t.Parallel()
	refusal, other := &reconcile.Refusal{}, errors.New("no answer")
	for _, row := range []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, true},
		{"two refusals", errors.Join(refusal, refusal), true},
		{"a refusal beside another error", errors.Join(refusal, other), false},
		{"another error", other, false},
	} {
		require.Equal(t, row.want, reconcile.OnlyRefusals(row.err), row.name)
	}
}
