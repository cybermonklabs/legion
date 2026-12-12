// The capture program of an envoy-infra release's retained shared record, the declared JetStream
// topology. capture-release-records.sh copies this tree over the release's Envoy module, with the
// head's internal/releaserecordtest, and builds and runs it there, so the table is written and read
// with the release's own types. Its cases carry the names the head's test reads
// (topology/release_records_test.go).
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/topology"
)

const (
	streamInfoPrefix   = "$JS.API.STREAM.INFO."
	consumerInfoPrefix = "$JS.API.CONSUMER.INFO."
)

func main() {
	records := []releaserecordtest.Record{{Package: "topology", Name: "topology", Write: writeTopology, Read: readTopology}}
	if err := releaserecordtest.Main(os.Args[1:], records); err != nil {
		fmt.Fprintln(os.Stderr, "release-records-capture:", err)
		os.Exit(1)
	}
}

// readTopology is how this release's check of the table takes a stream's or a consumer's
// configuration on the hub, with the table's version and inputs a stream's metadata holds under
// this release's keys.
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

// writeTopology writes this release's table: each row's stream configuration as its apply creates
// it, keyed by the STREAM.INFO subject that reads it back, and each declared consumer's, keyed by
// its CONSUMER.INFO subject.
func writeTopology() ([]releaserecordtest.WrittenCase, error) {
	var written []releaserecordtest.WrittenCase
	add := func(name, key string, value any) error {
		data, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %s: %w", name, err)
		}
		writtenCase, err := releaserecordtest.NewCase(name, key, data, value, readTopology)
		if err != nil {
			return err
		}
		written = append(written, writtenCase)
		return nil
	}
	for _, store := range topology.Declared() {
		if err := add("stream:"+store.Name(), streamInfoPrefix+store.Name(), store.Config()); err != nil {
			return nil, err
		}
		for _, consumer := range store.Consumers {
			if err := add("consumer:"+store.Name()+":"+consumer.Config.Durable, consumerInfoPrefix+store.Name()+"."+consumer.Config.Durable, consumer.Config); err != nil {
				return nil, err
			}
		}
	}
	return written, nil
}
