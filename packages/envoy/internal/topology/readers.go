package topology

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/topology"
)

// ApplyReaders makes and updates each reader on its stream as Apply does a declared store's
// consumer, with the same refusals. It reads the stream and never writes its configuration, which
// belongs to another owner. A reader whose stream the hub lacks is not made and is no error: absent
// names each such stream once.
func ApplyReaders(ctx context.Context, conn Requester, readers []topology.FixedReader) (changes []Change, absent []string, err error) {
	var refusals []error
	streams := readerStreams{}
	for _, reader := range readers {
		stream, err := streams.of(ctx, conn, reader.Stream)
		if err != nil {
			return changes, absent, errors.Join(append(refusals, err)...)
		}
		if !stream.found {
			if !slices.Contains(absent, reader.Stream) {
				absent = append(absent, reader.Stream)
			}
			continue
		}
		made, refused, err := applyConsumer(ctx, conn, reader.Stream, stream.replicas, reader.Consumer)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, absent, errors.Join(append(refusals, err)...)
		}
	}
	return changes, absent, errors.Join(refusals...)
}

// CheckReaders compares each reader with the hub's and nothing of its stream. A reader whose stream
// the hub lacks is missing.
func CheckReaders(ctx context.Context, conn Requester, readers []topology.FixedReader) ([]Difference, error) {
	var differences []Difference
	streams := readerStreams{}
	for _, reader := range readers {
		durable := reader.Consumer.Config.Durable
		stream, err := streams.of(ctx, conn, reader.Stream)
		if err != nil {
			return differences, err
		}
		if !stream.found {
			differences = append(differences, Difference{Stream: reader.Stream, Consumer: durable})
			continue
		}
		held, found, code, err := readConfig(ctx, conn, consumerInfoSubject(reader.Stream, durable), errCodeConsumerNotFound)
		eventline.APIErrorCode("CheckReaders", "CONSUMER.INFO", code)
		if err != nil {
			return differences, fmt.Errorf("read %s: %w", named(reader.Stream, durable), err)
		}
		if !found {
			differences = append(differences, Difference{Stream: reader.Stream, Consumer: durable})
			continue
		}
		compared, err := compareConsumer(reader.Consumer, held, stream.replicas)
		if err != nil {
			return differences, fmt.Errorf("read %s: %w", named(reader.Stream, durable), err)
		}
		differences = append(differences, compared.differences(reader.Stream, durable)...)
	}
	return differences, nil
}

type readerStream struct {
	found    bool
	replicas int
}

type readerStreams map[string]readerStream

func (s readerStreams) of(ctx context.Context, conn Requester, name string) (readerStream, error) {
	if stream, read := s[name]; read {
		return stream, nil
	}
	held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	eventline.APIErrorCode("readerStreams", "STREAM.INFO", code)
	if err != nil {
		return readerStream{}, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	stream := readerStream{found: found}
	if found {
		config, err := legacyConfig[nats.StreamConfig](held.Config)
		if err != nil {
			return readerStream{}, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		stream.replicas = config.Replicas
	}
	s[name] = stream
	return stream, nil
}
