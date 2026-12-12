package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/topology"
)

// Change is one change Apply made to the hub: a stream or a consumer it made (Field ""), or a field
// of one that it set.
type Change struct {
	// Stream is the stream's name, KV_<bucket> for a bucket, or OBJ_<store> for an object store.
	Stream string
	// Consumer is the consumer's name, "" for the stream itself.
	Consumer string
	// Field is the field set, by its name in the JetStream API, as Difference names it.
	Field string
	// From and To are the field's value on the hub before and after, as a person reads them.
	From, To string
}

// String is the line that names the change.
func (c Change) String() string {
	if c.Field == "" {
		return "made " + named(c.Stream, c.Consumer)
	}
	return fmt.Sprintf("%s: set %s from %s to %s", named(c.Stream, c.Consumer), showField(c.Field), c.From, c.To)
}

// Refusal is a difference Apply leaves as the hub holds it, with its reason.
type Refusal struct {
	Difference
	Reason string
}

// Error names the store, the field, both values and the reason.
func (r *Refusal) Error() string {
	return r.Difference.String() + ": " + r.Reason
}

// Overlap is two streams whose subjects overlap (topology.SubjectsOverlap).
type Overlap struct {
	Stream, Subject     string
	Other, OtherSubject string
}

// Error names both streams and both subjects.
func (o *Overlap) Error() string {
	return fmt.Sprintf("stream %s's subject %s overlaps stream %s's subject %s: Apply makes and updates no store of a table whose streams overlap",
		o.Stream, o.Subject, o.Other, o.OtherSubject)
}

// Apply makes missing stores and their declared consumers through conn and updates existing
// configurations in place. It compares every raw configuration key as Check does, preserving keys
// it refuses to change and returning a Refusal for each. It deletes nothing, sets no byte limit
// below the stored bytes, and lowers no other limit or replica count. A table whose subjects
// overlap is refused before any request. A refused declared stream-field change keeps the
// stream's old topology stamps; an undeclared metadata refusal does not prevent stamp updates.
//
// A new notification stream gets a fresh identity; every existing stream keeps its identity.
// Undeclared custom metadata is reported and refused, never removed. An existing consumer is
// updated with the update action alone, so one that vanishes after its read is never
// recreated under that name. In fresh mode Dispatch alone creates its durable; other declared
// consumers keep their fixed names in both modes. A dependent consumer write waits for the
// parent's actual replica assignment, then reads the consumer again. This wait uses ctx's
// deadline, or requestTimeout when ctx has none. Each request retains its own requestTimeout.
func Apply(ctx context.Context, conn Requester, stores []topology.Store, names ConsumerNames) ([]Change, error) {
	if err := overlaps(stores); err != nil {
		return nil, err
	}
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

// overlaps reports every overlapping pair before Apply sends any request.
func overlaps(stores []topology.Store) error {
	subjects := make([][]string, len(stores))
	for i, store := range stores {
		subjects[i] = store.Config().Subjects
	}
	var found []error
	for i := range stores {
		for j := i + 1; j < len(stores); j++ {
			for _, subject := range subjects[i] {
				for _, other := range subjects[j] {
					if topology.SubjectsOverlap(subject, other) {
						found = append(found, &Overlap{Stream: stores[i].Name(), Subject: subject, Other: stores[j].Name(), OtherSubject: other})
					}
				}
			}
		}
	}
	return errors.Join(found...)
}

// applyStore is Apply's work on one store.
func applyStore(ctx context.Context, conn Requester, store topology.Store, names ConsumerNames) ([]Change, []error, error) {
	name := store.Name()
	held, stored, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", named(name, ""), err)
	}
	if !found {
		config := store.CreateConfig()
		if name == topology.Stream {
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[topology.StreamIDMetadataKey] = nuid.Next()
		}
		if err := makeStream(ctx, conn, config); err != nil {
			return nil, nil, err
		}
		changes := []Change{{Stream: name}}
		for _, consumer := range store.Consumers {
			if names == FreshNames && freshNamed(name, consumer) {
				continue
			}
			change, err := makeConsumer(ctx, conn, name, consumer)
			if err != nil {
				return changes, nil, err
			}
			changes = append(changes, change)
		}
		return changes, nil, nil
	}
	compared, err := compareStream(store, held, stored)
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
			return nil, refusals, fmt.Errorf("update %s: %w", named(name, ""), err)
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

// applyConsumer updates only an existing consumer, or creates one the naming mode permits.
func applyConsumer(ctx context.Context, conn Requester, stream string, streamReplicas int, consumer topology.Consumer, names ConsumerNames) ([]Change, []error, error) {
	durable := consumer.Config.Durable
	existed, assignmentChecked := false, false
	var refusals []error
	for {
		held, _, found, err := readConfig(ctx, conn, consumerInfoSubject(stream, durable), errCodeConsumerNotFound)
		if err != nil {
			return nil, refusals, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		if !found {
			if existed {
				return nil, refusals, fmt.Errorf("update %s: it vanished while waiting for the parent assignment; nothing was made under its name", named(stream, durable))
			}
			if names == FreshNames && freshNamed(stream, consumer) {
				return nil, nil, nil
			}
			copies := replicasOf(consumer.Config, streamReplicas)
			if !assignmentChecked && copies > 1 && copies <= streamReplicas {
				if err := awaitStreamAssignment(ctx, conn, stream, copies); err != nil {
					return nil, nil, fmt.Errorf("make %s: %w", named(stream, durable), err)
				}
				assignmentChecked = true
				continue
			}
			change, err := makeConsumer(ctx, conn, stream, consumer)
			if err != nil {
				return nil, nil, err
			}
			return []Change{change}, nil, nil
		}
		existed = true
		compared, err := compareConsumer(consumer, held, streamReplicas)
		if err != nil {
			return nil, refusals, fmt.Errorf("read %s: %w", named(stream, durable), err)
		}
		update, changes, refused, err := updated(compared, stream, durable)
		refusals = refused
		if err != nil {
			return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
		}
		copies := replicasOf(update.legacy, streamReplicas)
		if len(changes) > 0 && !assignmentChecked && copies > replicasOf(compared.deployed, streamReplicas) && copies <= streamReplicas {
			if err := awaitStreamAssignment(ctx, conn, stream, copies); err != nil {
				return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
			}
			assignmentChecked = true
			continue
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
				return nil, refusals, fmt.Errorf("update %s: %w", named(stream, durable), err)
			}
		}
		return changes, refusals, nil
	}
}

// assignmentInterval follows streamset's pause between STREAM.INFO lookups of accepted changes.
const assignmentInterval = 25 * time.Millisecond

// awaitStreamAssignment waits for the assignment a dependent consumer needs. Config.Replicas
// reports the accepted count before the assignment reaches it. Cluster.Replicas can include
// desired peers too (nats-server's clusterInfo), so the wait also requires no Cluster.Desired.
// Cluster.Replicas lists followers, so len(cluster.Replicas)+1 includes the named leader.
// Offline or non-current peers still count: this is not an all-replicas-online barrier.
func awaitStreamAssignment(ctx context.Context, conn Requester, stream string, copies int) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout)
		defer cancel()
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, err)
		}
		var info struct {
			Config *struct {
				Replicas int `json:"num_replicas"`
			} `json:"config"`
			Cluster *nats.ClusterInfo `json:"cluster"`
		}
		if err := request(ctx, conn, streamInfoSubject(stream), nil, &info); err != nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, err)
		}
		if info.Config == nil {
			return fmt.Errorf("wait for stream %s's %d-copy assignment: the answer holds no config", stream, copies)
		}
		cluster := info.Cluster
		if info.Config.Replicas >= copies && cluster != nil && cluster.Leader != "" && cluster.Desired == nil && len(cluster.Replicas)+1 >= copies {
			return nil
		}
		if timer == nil {
			timer = time.NewTimer(assignmentInterval)
		} else {
			timer.Reset(assignmentInterval)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for stream %s's %d-copy assignment: %w", stream, copies, ctx.Err())
		case <-timer.C:
		}
	}
}

// makeStream creates the stream config declares, with the allow_atomic its row declares
// (topology.Store.CreateConfig), which nats.go's StreamConfig cannot carry.
func makeStream(ctx context.Context, conn Requester, config topology.WireConfig) error {
	body, err := json.Marshal(config)
	if err == nil {
		err = request(ctx, conn, streamCreateSubject(config.Name), body, nil)
	}
	if err != nil {
		return fmt.Errorf("make %s: %w", named(config.Name, ""), err)
	}
	return nil
}

// makeConsumer creates consumer on stream and returns the change naming it.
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

// update holds the raw configuration sent by an update and its legacy decode.
type update[C any] struct {
	held   rawConfig
	legacy C
}

// updated sets each permitted difference and keeps every refused value in the raw configuration.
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
	for _, key := range compared.keys {
		if key.refused != "" {
			refusals = append(refusals, &Refusal{Difference: key.difference(stream, consumer), Reason: key.refused})
			continue
		}
		changes = append(changes, Change{Stream: stream, Consumer: consumer, Field: key.key, From: key.deployed, To: key.declared})
		if key.value == nil {
			delete(config, key.key)
		} else {
			config[key.key] = key.value
		}
	}
	return update[C]{held: config, legacy: legacy}, changes, refusals, nil
}

// fieldKeys are the JSON keys a change of the declared field sets.
func fieldKeys(field string) []string {
	switch {
	case strings.HasPrefix(field, metadataPrefix):
		return []string{"metadata"}
	case field == "filter_subject":
		return []string{"filter_subject", "filter_subjects"}
	}
	return []string{field}
}

// setFields writes permitted declared values and reports every refused field.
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
