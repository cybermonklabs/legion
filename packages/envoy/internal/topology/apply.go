package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

type Change struct {
	Stream   string
	Consumer string
	Field    string
	From, To string
}

func (c Change) String() string {
	if c.Field == "" {
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

type Refusal struct {
	Difference
	Reason string
}

func (r *Refusal) Error() string {
	return r.String() + ": " + r.Reason
}

type UnansweredWrite struct {
	Changes []Change
	Err     error
}

func (e *UnansweredWrite) Error() string { return e.Err.Error() }

func (e *UnansweredWrite) Unwrap() error { return e.Err }

func unansweredWrite(err error, changes ...Change) error {
	if isAPIError(err, ErrCodeTemporarilyUnavailable) {
		return &UnansweredWrite{Changes: changes, Err: err}
	}
	return err
}

func Apply(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	var changes []Change
	var refusals []error
	for _, store := range stores {
		made, refused, err := applyStore(ctx, conn, store, names)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, errors.Join(append(refusals, err)...)
		}
	}
	return changes, errors.Join(refusals...)
}

func applyStore(ctx context.Context, conn Requester, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		if err := makeStream(ctx, conn, store.Config()); err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: name})
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
			if names == FreshNames && consumer.FreshlyNamed {
				continue
			}
			change, err := makeConsumer(ctx, conn, name, consumer)
			if err != nil {
				return changes, nil, unansweredWrite(err, Change{Stream: name, Consumer: consumer.Config.Durable})
			}
			changes = append(changes, change)
		}
		return changes, nil, nil
	}
	compared, err := compareStream(store, held)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	update, changes, refusals, err := updated(compared, name, "")
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
	}
	if len(changes) > 0 {
		body, err := json.Marshal(update.held)
		if err == nil {
			err = request(ctx, conn, streamUpdateSubject(name), body, nil)
		}
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(name, ""), err), changes...)
		}
	}
	for _, consumer := range store.Consumers {
		made, refused, err := applyConsumer(ctx, conn, name, update.legacy.Replicas, consumer, names)
		changes = append(changes, made...)
		refusals = append(refusals, refused...)
		if err != nil {
			return changes, refusals, err
		}
	}
	return changes, refusals, nil
}

func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	held, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	if !found {
		if names == FreshNames && consumer.FreshlyNamed {
			return nil, nil, nil
		}
		change, err := makeConsumer(ctx, conn, stream, consumer)
		if err != nil {
			return nil, nil, unansweredWrite(err, Change{Stream: stream, Consumer: durable})
		}
		return []Change{change}, nil, nil
	}
	compared, err := compareConsumer(consumer, held, streamReplicas)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(stream, durable), err)
	}
	update, changes, refusals, err := updated(compared, stream, durable)
	if err != nil {
		return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
	}
	if len(changes) > 0 {
		body, err := json.Marshal(consumerRequest{Stream: stream, Config: update.held, Action: "update"})
		if err == nil {
			err = request(ctx, conn, consumerCreateSubject(stream, durable, update.legacy), body, nil)
		}
		if isAPIError(err, errCodeConsumerDoesNotExist) {
			return nil, refusals, fmt.Errorf("update %s: it vanished after the read; nothing was made under its name: %w", named(stream, durable), err)
		}
		if err != nil {
			return nil, refusals, unansweredWrite(fmt.Errorf("update %s: %w", named(stream, durable), err), changes...)
		}
	}
	return changes, refusals, nil
}

func makeStream(ctx context.Context, conn Requester, config nats.StreamConfig) error {
	body, err := json.Marshal(config)
	if err == nil {
		err = request(ctx, conn, streamCreateSubject(config.Name), body, nil)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", named(config.Name, ""), err)
	}
	return nil
}

func makeConsumer(ctx context.Context, conn Requester, stream string, consumer topology.Consumer) (Change, error) {
	config := consumer.Config
	body, err := json.Marshal(consumerRequest{Stream: stream, Config: config, Action: "create"})
	if err == nil {
		err = request(ctx, conn, consumerCreateSubject(stream, config.Durable, config), body, nil)
	}
	if err != nil {
		return Change{}, fmt.Errorf("make %s: %w", named(stream, config.Durable), err)
	}
	return Change{Stream: stream, Consumer: config.Durable}, nil
}

type update[C any] struct {
	held   rawConfig
	legacy C
}

func updated[C any](compared comparison[C], stream, consumer string) (update[C], []Change, []error, error) {
	legacy := compared.deployed
	changes, refusals := setFields(compared.fields, stream, consumer, &legacy)
	config := maps.Clone(compared.held)
	if len(changes) > 0 {
		object, err := configObject(legacy)
		if err != nil {
			return update[C]{}, nil, refusals, err
		}
		for _, change := range changes {
			for _, key := range fieldKeys(change.Field) {
				if value, ok := object[key]; ok {
					config[key] = value
				} else {
					delete(config, key)
				}
			}
		}
	}
	var unset []string
	for _, key := range compared.keys {
		if key.refused != "" {
			refusals = append(refusals, &Refusal{Difference: key.difference(stream, consumer), Reason: key.refused})
			continue
		}
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: key.key, From: key.deployed, To: key.declared})
		if name, ok := strings.CutPrefix(key.key, metadataPrefix); ok {
			unset = append(unset, name)
		} else if key.value == nil {
			delete(config, key.key)
		} else {
			config[key.key] = key.value
		}
	}
	if len(unset) > 0 {
		if err := removeMetadata(config, unset); err != nil {
			return update[C]{}, nil, refusals, err
		}
	}
	return update[C]{held: config, legacy: legacy}, changes, refusals, nil
}

func fieldKeys(field string) []string {
	switch {
	case strings.HasPrefix(field, metadataPrefix):
		return []string{"metadata"}
	case field == "filter_subject":
		return []string{"filter_subject", "filter_subjects"}
	}
	return []string{field}
}

func removeMetadata(config rawConfig, names []string) error {
	var metadata map[string]string
	if err := json.Unmarshal(config["metadata"], &metadata); err != nil {
		return fmt.Errorf("decode its metadata: %w", err)
	}
	for _, name := range names {
		delete(metadata, name)
	}
	if len(metadata) == 0 {
		delete(config, "metadata")
		return nil
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	config["metadata"] = data
	return nil
}

func setFields[C any](f fields[C], stream, consumer string, config *C) ([]Change, []error) {
	var changes []Change
	var refusals []error
	for _, field := range f {
		if field.refused != "" {
			refusals = append(refusals, &Refusal{Difference: field.difference(stream, consumer), Reason: field.refused})
			continue
		}
		field.set(config)
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: field.name, From: field.deployed, To: field.declared})
	}
	return changes, refusals
}
