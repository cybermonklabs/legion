package topology_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/topology"
)

var updateReleaseRecords = flag.Bool("update", false, "rewrite testdata/release-records/head/topology.json from what the head writes")

// topologyRecord is the record name of the declared table as the hub stores it: each row's stream
// configuration as an apply creates it, keyed by the STREAM.INFO subject that reads it back, and
// each declared consumer's, keyed by its CONSUMER.INFO subject.
const topologyRecord = "topology"

const (
	streamInfoPrefix   = "$JS.API.STREAM.INFO."
	consumerInfoPrefix = "$JS.API.CONSUMER.INFO."
)

// readTopology is how a check of the table takes a stream's or a consumer's configuration on the
// hub: decoded as nats.go's type, with the table's version and inputs a stream's metadata holds
// under the reader's keys.
func readTopology(key string, data []byte) (any, map[string]any, error) {
	switch {
	case strings.HasPrefix(key, streamInfoPrefix):
		var config nats.StreamConfig
		if err := json.Unmarshal(data, &config); err != nil {
			return nil, nil, err
		}
		return config, map[string]any{
			"version": config.Metadata[topology.VersionMetadataKey],
			"inputs":  config.Metadata[topology.InputsMetadataKey],
		}, nil
	case strings.HasPrefix(key, consumerInfoPrefix):
		var config nats.ConsumerConfig
		if err := json.Unmarshal(data, &config); err != nil {
			return nil, nil, err
		}
		return config, nil, nil
	}
	return nil, nil, fmt.Errorf("%s is no stream's or consumer's info subject", key)
}

// headTopology is the head's table, a case for each row's stream and each declared consumer.
func headTopology(t *testing.T) []releaserecordtest.HeadCase {
	t.Helper()
	var cases []releaserecordtest.HeadCase
	add := func(name, key string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the head's %s: %v", name, err)
		}
		cases = append(cases, releaserecordtest.HeadCase{Name: name, Key: key, Bytes: data, Value: value})
	}
	for _, store := range topology.Declared() {
		add("stream:"+store.Name(), streamInfoPrefix+store.Name(), store.Config())
		for _, consumer := range store.Consumers {
			add("consumer:"+store.Name()+":"+consumer.Config.Durable, consumerInfoPrefix+store.Name()+"."+consumer.Config.Durable, consumer.Config)
		}
	}
	return cases
}

// The head reads each row of the table a deployed envoy-infra release declares, field by field as
// the release's apply creates it, declares that row too, and finds the table's version and inputs
// in the CI revisions stream's metadata under the keys the release wrote them.
func TestTheHeadReadsTheDeployedReleasesTopology(t *testing.T) {
	t.Parallel()
	var declared []string
	for _, c := range headTopology(t) {
		declared = append(declared, c.Name)
	}
	for _, tag := range releaserecordtest.Tags(t) {
		written := releaserecordtest.ReadWritten(t, tag, topologyRecord)
		var rows []string
		for _, c := range written.Cases {
			rows = append(rows, c.Name)
		}
		if !slices.Contains(rows, "stream:"+topology.CIRevisionsStream) {
			t.Fatalf("%s's table holds the rows %v, and none of %s, the stream whose metadata carries the table's version", tag, rows, topology.CIRevisionsStream)
		}
		for _, c := range written.Cases {
			t.Run(tag+"/"+c.Name, func(t *testing.T) {
				if !slices.Contains(declared, c.Name) {
					t.Errorf("%s declares %s, which the head's table does not: %v", tag, c.Name, declared)
				}
				releaserecordtest.RequireHeadReadsCase(t, c, readTopology)
			})
		}
	}
}

// Each deployed envoy-infra release read each row of the head's table, as the head's apply creates
// it now, field by field, and found the table's version and inputs under the keys the head wrote
// them.
func TestTheDeployedReleaseReadsTheHeadsTopology(t *testing.T) {
	t.Parallel()
	cases := headTopology(t)
	releaserecordtest.RequireHead(t, topologyRecord, "go test ./topology -run '^TestTheDeployedReleaseReadsTheHeadsTopology$' -update", cases, readTopology, *updateReleaseRecords)
	for _, tag := range releaserecordtest.Tags(t) {
		releaserecordtest.RequireReleaseReads(t, tag, topologyRecord, cases, readTopology)
	}
}
