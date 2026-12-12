package topology_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// sourcePair is a bucket and a stream that sources it through each epoch's consumer, with
// transforms shaped like the notification stream's, as a row of the table would declare them.
func sourcePair() []topology.Store {
	origin := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: "records", History: 1, MaxBytes: 1 << 20}}
	destination := topology.Store{
		Stream: &nats.StreamConfig{Name: "NOTES", Subjects: []string{"notes.>"}, MaxBytes: 1 << 20},
		ConsumerSource: &topology.ConsumerSource{
			Origin: "KV_records", ConsumerPrefix: "heads_", DeliverPrefix: "deliver.heads",
			Transforms: []nats.SubjectTransformConfig{
				{Source: "$KV.records.h.*.*", Destination: "notes.context.{{wildcard(1)}}.{{wildcard(2)}}"},
				{Source: "$KV.records.h.sync", Destination: "notes.context.sync"},
			},
			MaxAckPending: 100,
		},
	}
	return []topology.Store{origin, destination}
}

// ValidateSources takes a destination whose origin is another row, whose transforms store inside
// its subjects, whose prefixes are literal and whose MaxAckPending is positive, and refuses, naming
// the row, each declaration that breaks one of those: an origin that is no row or the row itself,
// no transform, a transform with no source, one that stores outside the row's subjects, an empty
// consumer prefix or one holding a dot, an empty deliver prefix or one holding a wildcard, and a
// MaxAckPending of 0.
func TestValidateSourcesRefusesEachUnmakeableDeclaration(t *testing.T) {
	t.Parallel()
	if err := topology.ValidateSources(sourcePair()); err != nil {
		t.Fatalf("ValidateSources refused the pair: %v", err)
	}
	for _, row := range []struct {
		name, refusal string
		change        func(*topology.ConsumerSource)
	}{
		{"an origin no row holds", "is not another row", func(s *topology.ConsumerSource) { s.Origin = "KV_absent" }},
		{"the row itself as origin", "is not another row", func(s *topology.ConsumerSource) { s.Origin = "NOTES" }},
		{"no transform", "names no subject transform", func(s *topology.ConsumerSource) { s.Transforms = nil }},
		{"a transform with no source", "has no source subject", func(s *topology.ConsumerSource) { s.Transforms[1].Source = "" }},
		{"a transform outside the row's subjects", "outside the row's subjects", func(s *topology.ConsumerSource) {
			s.Transforms[0].Destination = "elsewhere.{{wildcard(1)}}.{{wildcard(2)}}"
		}},
		{"a transform onto the subjects' prefix alone", "outside the row's subjects", func(s *topology.ConsumerSource) { s.Transforms[1].Destination = "notes" }},
		{"an empty consumer prefix", "consumer prefix", func(s *topology.ConsumerSource) { s.ConsumerPrefix = "" }},
		{"a consumer prefix holding a dot", "consumer prefix", func(s *topology.ConsumerSource) { s.ConsumerPrefix = "heads." }},
		{"an empty deliver prefix", "deliver prefix", func(s *topology.ConsumerSource) { s.DeliverPrefix = "" }},
		{"a deliver prefix holding a wildcard", "deliver prefix", func(s *topology.ConsumerSource) { s.DeliverPrefix = "deliver.*" }},
		{"no MaxAckPending", "MaxAckPending", func(s *topology.ConsumerSource) { s.MaxAckPending = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stores := sourcePair()
			source := *stores[1].ConsumerSource
			source.Transforms = append([]nats.SubjectTransformConfig(nil), source.Transforms...)
			row.change(&source)
			stores[1].ConsumerSource = &source
			err := topology.ValidateSources(stores)
			if err == nil || !strings.Contains(err.Error(), "row NOTES's consumer source") || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("ValidateSources returned %v, want a refusal of row NOTES naming %q", err, row.refusal)
			}
		})
	}
}

// Every consumer source the table declares is one ValidateSources takes.
func TestEveryConsumerSourceTheTableDeclaresIsValid(t *testing.T) {
	t.Parallel()
	if err := topology.ValidateSources(topology.Declared()); err != nil {
		t.Fatal(err)
	}
}

// An epoch's consumer is the prefix followed by its epoch, 1 or more, in decimal without a leading
// zero, and delivers to the deliver prefix, a dot and the epoch; no other name is an epoch's.
func TestAnEpochsConsumerIsItsPrefixAndItsEpoch(t *testing.T) {
	t.Parallel()
	source := *sourcePair()[1].ConsumerSource
	if got := source.ConsumerName(12); got != "heads_12" {
		t.Fatalf("epoch 12's consumer is %q", got)
	}
	if got := source.DeliverSubject(12); got != "deliver.heads.12" {
		t.Fatalf("epoch 12's deliver subject is %q", got)
	}
	for name, want := range map[string]uint64{"heads_1": 1, "heads_12": 12, "heads_0": 0, "heads_01": 0, "heads_": 0, "heads_x": 0, "other_1": 0, "heads_1x": 0} {
		epoch, ok := source.Epoch(name)
		if ok != (want > 0) || epoch != want {
			t.Errorf("Epoch(%q) is %d, %t, want %d", name, epoch, ok, want)
		}
	}
}
