package topology

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/nats-io/nats.go"
)

// Reading is one stream as one answer to its STREAM.INFO holds it. Keys are its raw configuration,
// the keys nats.go's StreamConfig does not decode among them, so an update made from a reading
// (Set) keeps every one its caller does not change.
type Reading struct {
	Config nats.StreamConfig
	State  nats.StreamState
	Keys   map[string]json.RawMessage
}

// ReadStream reads stream through conn, within requestTimeout, and reports whether the hub holds it.
func ReadStream(ctx context.Context, conn Requester, stream string) (Reading, bool, error) {
	var answer struct {
		Config rawConfig        `json:"config"`
		State  nats.StreamState `json:"state"`
	}
	found, err := readInfo(ctx, conn, streamInfoSubject(stream), errCodeStreamNotFound, &answer)
	if err != nil || !found {
		return Reading{}, false, err
	}
	if answer.Config == nil {
		return Reading{}, false, fmt.Errorf("the answer on %s holds no config", streamInfoSubject(stream))
	}
	config, err := legacyConfig[nats.StreamConfig](answer.Config)
	if err != nil {
		return Reading{}, false, err
	}
	return Reading{Config: config, State: answer.State, Keys: answer.Config}, true, nil
}

// Set sends one update of the stream r reads: its configuration as r holds it, with each field set
// changes. set replaces a slice or a map, never an element of one, since r keeps its own.
func (r Reading) Set(ctx context.Context, conn Requester, set func(*nats.StreamConfig)) error {
	name, config := r.Config.Name, r.Config
	set(&config)
	keys, err := changedKeys(r.Keys, r.Config, config)
	if err != nil {
		return fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	body, err := json.Marshal(keys)
	if err == nil {
		err = write(ctx, conn, streamUpdateSubject(name), body)
	}
	if err != nil {
		return unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), Change{Stream: name})
	}
	return nil
}

// ConsumerReading is one consumer as one answer to its CONSUMER.INFO holds it, as Reading is a
// stream.
type ConsumerReading struct {
	Stream string
	Config nats.ConsumerConfig
	Keys   map[string]json.RawMessage
}

// ReadConsumer reads stream's consumer durable through conn, within requestTimeout, and reports
// whether the hub holds it.
func ReadConsumer(ctx context.Context, conn Requester, stream, durable string) (ConsumerReading, bool, error) {
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil || !found {
		return ConsumerReading{}, false, err
	}
	config, err := legacyConfig[nats.ConsumerConfig](held)
	if err != nil {
		return ConsumerReading{}, false, err
	}
	return ConsumerReading{Stream: stream, Config: config, Keys: held}, true, nil
}

// ConsumerUpdateSubject is the subject an update of config, a consumer of stream, is sent on, so a
// caller can tell whether its grant holds the update before it sends one.
func ConsumerUpdateSubject(stream string, config nats.ConsumerConfig) string {
	return consumerCreateSubject(stream, config.Durable, config)
}

// Set sends one update of the consumer r reads, as Reading.Set does of a stream, with the update
// action alone, which nats-server refuses for a consumer it lacks.
func (r ConsumerReading) Set(ctx context.Context, conn Requester, set func(*nats.ConsumerConfig)) error {
	durable, config := r.Config.Durable, r.Config
	set(&config)
	keys, err := changedKeys(r.Keys, r.Config, config)
	if err != nil {
		return fmt.Errorf("update %s: %w", named(r.Stream, durable), err)
	}
	body, err := json.Marshal(consumerRequest{Stream: r.Stream, Config: keys, Action: "update"})
	if err == nil {
		err = write(ctx, conn, ConsumerUpdateSubject(r.Stream, config), body)
	}
	if err != nil {
		return unansweredWrite(fmt.Errorf("update %s: %w", named(r.Stream, durable), err), Change{Stream: r.Stream, Consumer: durable})
	}
	return nil
}

func changedKeys(held rawConfig, before, after any) (rawConfig, error) {
	was, err := configObject(before)
	if err != nil {
		return nil, err
	}
	now, err := configObject(after)
	if err != nil {
		return nil, err
	}
	keys := maps.Clone(held)
	for key, value := range now {
		if !bytes.Equal(was[key], value) {
			keys[key] = value
		}
	}
	for key := range was {
		if _, ok := now[key]; !ok {
			delete(keys, key)
		}
	}
	return keys, nil
}
