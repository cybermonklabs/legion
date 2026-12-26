package fanouttest

import (
	"bytes"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

func TestReconcileRawCheckpointsRejectsUnexplainedObservedDeliveries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*[]RawWrite, *[]CheckpointOrigin)
	}{
		{"unexpected before active", func(raw *[]RawWrite, _ *[]CheckpointOrigin) {
			*raw = slices.Insert(*raw, 0, RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.checkpoint.0", StreamSequence: 89, Data: []byte("unexpected")})
		}},
		{"unmatched sequence", func(raw *[]RawWrite, _ *[]CheckpointOrigin) { (*raw)[2].StreamSequence = 102 }},
		{"unmatched stream", func(raw *[]RawWrite, _ *[]CheckpointOrigin) { (*raw)[2].Stream = "OTHER" }},
		{"unmatched stream below baseline sequence", func(raw *[]RawWrite, _ *[]CheckpointOrigin) {
			(*raw)[2].Stream, (*raw)[2].StreamSequence = "OTHER", 1
		}},
		{"unmatched subject", func(_ *[]RawWrite, origins *[]CheckpointOrigin) {
			(*origins)[2].Request.Subject = "$KV.envoy_fanout.checkpoint.1"
		}},
		{"unmatched body", func(raw *[]RawWrite, _ *[]CheckpointOrigin) { (*raw)[2].Data = []byte("different") }},
		{"unmatched header", func(raw *[]RawWrite, _ *[]CheckpointOrigin) {
			(*raw)[2].Header["Nats-Batch-Id"] = []string{"different"}
		}},
		{"missing header", func(raw *[]RawWrite, _ *[]CheckpointOrigin) { delete((*raw)[2].Header, "Nats-Batch-Id") }},
		{"repeated header", func(raw *[]RawWrite, _ *[]CheckpointOrigin) {
			(*raw)[2].Header["Nats-Batch-Id"] = []string{"ordinary", "ordinary"}
		}},
		{"ambiguous origin", func(_ *[]RawWrite, origins *[]CheckpointOrigin) { *origins = append(*origins, (*origins)[2]) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			baseline, raw, origins := checkpointCensusFixture()
			row.change(&raw, &origins)
			census, err := ReconcileRawCheckpoints(raw, baseline, origins)
			if err == nil || len(census.Unexplained) != 1 {
				t.Fatalf("unexplained or ambiguous observed raw checkpoint disappeared: census=%+v err=%v", census, err)
			}
		})
	}
}

func TestReconcileRawCheckpointsPreservesIdenticalDistinctWritesAndGaps(t *testing.T) {
	t.Parallel()
	baseline, raw, origins := checkpointCensusFixture()
	raw = append([]RawWrite{baseline.Checkpoint, {Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.owner.0", StreamSequence: 90, Data: []byte("owner")}}, raw...)
	census, err := ReconcileRawCheckpoints(raw, baseline, origins)
	if err != nil || len(census.Observed) != 3 || len(census.Missing) != 0 {
		t.Fatalf("three exact deliveries were not explained independently: %+v, %v", census, err)
	}
	if census.Observed[0].Origin.StreamSequence != 91 || census.Observed[1].Origin.StreamSequence != 92 || !bytes.Equal(census.Observed[0].Delivery.Data, census.Observed[1].Delivery.Data) {
		t.Fatalf("byte-identical witness writes lost their distinct sequences: %+v", census)
	}
	_, raw, origins = checkpointCensusFixture()
	raw = raw[1:]
	census, err = ReconcileRawCheckpoints(raw, baseline, origins)
	if err != nil || len(census.Observed) != 2 || len(census.Missing) != 1 || census.Missing[0].StreamSequence != 91 || census.Missing[0].Kind != "preactivation-witness" {
		t.Fatalf("absent witness was not left absent and reported separately: %+v, %v", census, err)
	}
	if census.Observed[0].Delivery.StreamSequence != 92 || census.Observed[1].Delivery.StreamSequence != 101 {
		t.Fatalf("a raw delivery was synthesized for the absent witness: %+v", census)
	}
}

func TestReconcileRawCheckpointsKeepsByteIdenticalActiveWritesDistinct(t *testing.T) {
	t.Parallel()
	baseline, raw, origins := checkpointCensusFixture()
	origins = append(origins, CheckpointOrigin{Kind: "accepted-active", Stream: "KV_envoy_fanout", StreamSequence: 102, Request: evidenceRequest("$KV.envoy_fanout.checkpoint.0", "Nats-Batch-Id: ordinary-next\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n", []byte("active"), 14, 15, `{"stream":"KV_envoy_fanout","seq":102,"batch":"ordinary-next","count":1}`)})
	raw = append(raw, RawWrite{Stream: "KV_envoy_fanout", Subject: "$KV.envoy_fanout.checkpoint.0", StreamSequence: 102, Header: natsgo.Header{"Nats-Batch-Id": {"ordinary-next"}, "Nats-Batch-Sequence": {"1"}, "Nats-Batch-Commit": {"1"}}, Data: []byte("active")})
	census, err := ReconcileRawCheckpoints(raw, baseline, origins)
	if err != nil || len(census.Observed) != 4 || len(census.Missing) != 0 {
		t.Fatalf("byte-identical active writes were not separately explained: %+v, %v", census, err)
	}
	if census.Observed[2].Origin.StreamSequence != 101 || census.Observed[3].Origin.StreamSequence != 102 {
		t.Fatalf("distinct accepted sequences collapsed: %+v", census)
	}
	raw = raw[:3]
	census, err = ReconcileRawCheckpoints(raw, baseline, origins)
	if err != nil || len(census.Observed) != 3 || len(census.Missing) != 1 || census.Missing[0].StreamSequence != 102 {
		t.Fatalf("one identical delivery explained two distinct accepted writes: %+v, %v", census, err)
	}
}

func TestRawWritesFinishClosesTheObservedSnapshot(t *testing.T) {
	t.Parallel()
	watch := &RawWrites{writes: []RawWrite{{StreamSequence: 91, Data: []byte("same")}, {StreamSequence: 92, Data: []byte("same")}}}
	snapshot, err := watch.Finish()
	if err != nil || !watch.closed || snapshot.ClosedAt.IsZero() || len(snapshot.Writes) != 2 || snapshot.Writes[0].StreamSequence != 91 || snapshot.Writes[1].StreamSequence != 92 {
		t.Fatalf("final observation did not retain both actual entries and its close boundary: %+v, %v", snapshot, err)
	}
	snapshot.Writes[0].StreamSequence = 999
	seen, err := watch.Seen()
	if err != nil || len(seen) != 2 || seen[0].StreamSequence != 91 {
		t.Fatalf("snapshot mutation changed the observed record: %+v, %v", seen, err)
	}
}

func checkpointCensusFixture() (AcquisitionBaseline, []RawWrite, []CheckpointOrigin) {
	baseline, publications := firstAcquisitionFixture()
	origins := []CheckpointOrigin{
		{Kind: "preactivation-witness", Stream: "KV_envoy_fanout", StreamSequence: 91, Request: publications[2]},
		{Kind: "preactivation-witness", Stream: "KV_envoy_fanout", StreamSequence: 92, Request: publications[3]},
		{Kind: "accepted-active", Stream: "KV_envoy_fanout", StreamSequence: 101, Request: evidenceRequest("$KV.envoy_fanout.checkpoint.0", "Nats-Batch-Id: ordinary\r\nNats-Batch-Sequence: 1\r\nNats-Batch-Commit: 1\r\n", []byte("active"), 12, 13, `{"stream":"KV_envoy_fanout","seq":101,"batch":"ordinary","count":1}`)},
	}
	var raw []RawWrite
	for _, origin := range origins {
		header := natsgo.Header{"Nats-Batch-Id": {"witness"}, "Nats-Batch-Sequence": {"1"}, "Nats-Expected-Stream": {"KV_envoy_fanout"}, "Nats-Expected-Last-Subject-Sequence": {"80"}, "Envoy-Checkpoint-Stream-Id": {"state"}, "Envoy-Checkpoint-Stored-Seq": {"80"}}
		if origin.StreamSequence == 92 {
			header["Nats-Batch-Sequence"] = []string{"2"}
			header["Nats-Batch-Commit"] = []string{"1"}
			header["Nats-Expected-Last-Subject-Sequence"] = []string{"90"}
			header["Nats-Expected-Last-Subject-Sequence-Subject"] = []string{"$KV.envoy_fanout.owner.0"}
		}
		if origin.StreamSequence == 101 {
			header = natsgo.Header{"Nats-Batch-Id": {"ordinary"}, "Nats-Batch-Sequence": {"1"}, "Nats-Batch-Commit": {"1"}}
		}
		raw = append(raw, RawWrite{Stream: origin.Stream, Subject: origin.Request.Subject, StreamSequence: origin.StreamSequence, Header: header, Data: bytes.Clone(origin.Request.Data)})
	}
	return baseline, raw, origins
}
