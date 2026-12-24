//go:build natslive

package fanouttest_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// With Options.Marks, Stores makes envoy_session_marks and envoy_session_ends in the store account
// that holds them, each with a stream identity in its metadata, which the mark store reads before
// its first write, and each partition's end durable as provisioning makes it
// (scan.EndReaderConsumerConfig). Without it, Stores makes neither bucket and no end durable.
func TestTheMarksSwitchMakesBothBucketsAndTheEndDurable(t *testing.T) {
	t.Parallel()
	const partitions = 2
	buckets := []string{"KV_" + topology.SessionMarksBucket, "KV_" + topology.SessionEndsBucket}
	for _, marks := range []bool{true, false} {
		rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: partitions})
		ops := rig.ConnectOperators(t, 0)
		fanouttest.Stores(t, ops, fanouttest.Options{Partitions: partitions, Marks: marks})
		js := ops.AccountJetStream(nativeaccounts.AccountOf(buckets[0]))
		ctx := testnats.Context(t)
		for _, name := range buckets {
			s, err := js.Stream(ctx, name)
			switch {
			case !marks && errors.Is(err, jetstream.ErrStreamNotFound):
			case !marks:
				t.Errorf("without the switch, %s reads %v, %v; want no such stream", name, s, err)
			case err != nil:
				t.Fatalf("with the switch, read %s: %v", name, err)
			case s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey] == "":
				t.Errorf("%s carries no stream identity in its metadata: %v", name, s.CachedInfo().Config.Metadata)
			}
		}
		if !marks {
			continue
		}
		ends, err := js.Stream(ctx, buckets[1])
		if err != nil {
			t.Fatalf("read %s: %v", buckets[1], err)
		}
		var durables []string
		names := ends.ConsumerNames(ctx)
		for name := range names.Name() {
			durables = append(durables, name)
		}
		if err := names.Err(); err != nil {
			t.Fatalf("list %s's durables: %v", buckets[1], err)
		}
		var want []string
		for p := range uint32(partitions) {
			config := scan.EndReaderConsumerConfig(p)
			want = append(want, config.Durable)
			c, err := js.Consumer(ctx, buckets[1], config.Durable)
			if err != nil {
				t.Fatalf("read partition %d's end durable: %v", p, err)
			}
			if held := c.CachedInfo().Config; held.FilterSubject != config.FilterSubject || held.AckPolicy != config.AckPolicy || held.DeliverPolicy != config.DeliverPolicy {
				t.Errorf("partition %d's end durable is %+v, want %+v", p, held, config)
			}
		}
		if !slices.Equal(slices.Sorted(slices.Values(durables)), want) {
			t.Errorf("%s holds the durables %v, want each partition's end durable %v", buckets[1], durables, want)
		}
	}
}

// The rig's envoy_presence made with a presence age of 30 seconds removes a presence key put and
// left there by age alone, by stream time, with no delete or purge marker in its place, and no call
// of AgeOutPresence.
func TestTheRigExpiresPresenceAtItsConfiguredAge(t *testing.T) {
	t.Parallel()
	const age = 30 * time.Second
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{PresenceAge: age})
	stream := "KV_" + native.PresenceBucket
	s, err := ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if held := s.CachedInfo().Config.MaxAge; held != age {
		t.Fatalf("%s was made with MaxAge %v, want %v", stream, held, age)
	}
	put := time.Now()
	seq := fanouttest.PutPresence(t, ops, "ses_presence_age", "instance-a")
	testwait.Until(t, stream+" to remove the presence by age", func() (jetstream.StreamState, bool) {
		info, err := s.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return info.State, info.State.Msgs == 0
	})
	if gone := time.Since(put); gone < age {
		t.Fatalf("the presence left %s after %v, before its age %v", stream, gone, age)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if info.State.LastSeq != seq || info.State.FirstSeq != seq+1 {
		t.Fatalf("%s holds sequences %d to %d after the presence at %d aged out, want nothing stored after it", stream, info.State.FirstSeq, info.State.LastSeq, seq)
	}
}
