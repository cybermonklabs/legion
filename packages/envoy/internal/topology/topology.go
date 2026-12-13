// Package topology reconciles every declared stream, bucket, object store and consumer with its
// row in github.com/sjawhar/envoy/topology. Apply refuses overlapping subjects before sending a
// request, creates missing stores and updates existing settings without deleting data. Check
// compares every raw configuration key and changes nothing. Rows takes the connected hub's
// copies. In fresh-name mode only Dispatch's durable is left to its creator.
package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/topology"
)

// Requester sends one request of the JetStream API and returns its answer, as *nats.Conn's
// RequestWithContext does. Apply and Check send each request through it, so the answers arrive
// under its connection's inbox prefix (nats.CustomInboxPrefix).
type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

// jsAPI is the prefix of every JetStream API subject.
const jsAPI = "$JS.API."

// RecoveryMetadataPrefix begins each restored stream's recovery record key. The suffix is the
// new stream identity. Reconciliation keeps every record so later restores retain the full chain.
const RecoveryMetadataPrefix = "envoy_recovery."

// APIError is the error object of a JetStream API answer: its status code, nats-server's error
// code (server/errors.json) and its description.
type APIError struct {
	Code        int    `json:"code"`
	ErrCode     uint16 `json:"err_code"`
	Description string `json:"description"`
}

// Error is the description with both codes.
func (e *APIError) Error() string {
	return fmt.Sprintf("%s (status %d, error code %d)", e.Description, e.Code, e.ErrCode)
}

// The error codes of nats-server v2.15.1's answers that Apply and Check read (server/errors.json).
const (
	// errCodeStreamNotFound is JSStreamNotFoundErr, the answer for a stream the hub lacks.
	errCodeStreamNotFound = 10059
	// errCodeConsumerNotFound is JSConsumerNotFoundErr, the answer for a consumer the hub lacks.
	errCodeConsumerNotFound = 10014
	// errCodeConsumerDoesNotExist is JSConsumerDoesNotExist, the answer to an update of a consumer
	// the hub lacks.
	errCodeConsumerDoesNotExist = 10149
)

// isAPIError reports whether err is an answer of the JetStream API with the error code code.
func isAPIError(err error, code uint16) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.ErrCode == code
}

// requestTimeout bounds each request of the JetStream API that Apply and Check send, as nats.go
// v1.55.0's jetstream client bounds each of its own (defaultAPITimeout, jetstream/jetstream.go:461):
// a request whose answer is lost fails after it, though the caller's context, envoy-infra
// topology's among them, has no deadline.
const requestTimeout = 5 * time.Second

// request sends body on subject through conn, bounded by requestTimeout within ctx, and decodes
// the answer into answer, unless answer is nil. An answer that holds an error object returns it as
// an *APIError.
func request(ctx context.Context, conn Requester, subject string, body []byte, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	msg, err := conn.RequestWithContext(ctx, subject, body)
	if err != nil {
		return err
	}
	var failed struct {
		Error *APIError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &failed); err != nil {
		return fmt.Errorf("decode the answer on %s: %w", subject, err)
	}
	if failed.Error != nil {
		return failed.Error
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(msg.Data, answer); err != nil {
		return fmt.Errorf("decode the answer on %s: %w", subject, err)
	}
	return nil
}

// rawConfig is a stream's or a consumer's configuration as nats-server returns it: each JSON key
// with its value, every key the server reports among them.
type rawConfig map[string]json.RawMessage

// readConfig reads the config object of the info answer on subject, a stream's or a consumer's,
// and reports false, with no error, where the answer is the error code missing: a stream or a
// consumer the hub lacks.
func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (rawConfig, uint64, bool, error) {
	var answer struct {
		Config rawConfig        `json:"config"`
		State  nats.StreamState `json:"state"`
	}
	err := request(ctx, conn, subject, nil, &answer)
	if isAPIError(err, missing) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if answer.Config == nil {
		return nil, 0, false, fmt.Errorf("the answer on %s holds no config", subject)
	}
	return answer.Config, answer.State.Bytes, true, nil
}

// legacyConfig is held decoded as nats.go's legacy configuration type C, the type streamFields,
// consumerFields and setFields read and write. Both speak the server's wire names; a key C has no
// field for is the rule table's (keyDifferences).
func legacyConfig[C any](held rawConfig) (C, error) {
	var config C
	data, err := json.Marshal(held)
	if err != nil {
		return config, err
	}
	err = json.Unmarshal(data, &config)
	return config, err
}

// configObject is config, a legacy configuration, marshaled as the raw configuration it sends.
func configObject(config any) (rawConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	var object rawConfig
	err = json.Unmarshal(data, &object)
	return object, err
}

// The JetStream API subjects Apply and Check send, each within the topology service's grant
// (natsgrant.Topology).
func streamInfoSubject(stream string) string   { return jsAPI + "STREAM.INFO." + stream }
func streamCreateSubject(stream string) string { return jsAPI + "STREAM.CREATE." + stream }
func streamUpdateSubject(stream string) string { return jsAPI + "STREAM.UPDATE." + stream }
func consumerInfoSubject(stream, durable string) string {
	return jsAPI + "CONSUMER.INFO." + stream + "." + durable
}

// consumerCreateSubject is the subject of a create or an update of the consumer durable on stream
// whose configuration is config: the one that ends in its filter subject where it has one filter
// subject other than >, as nats.go v1.55.0 sends it (jsm.go:515-525), and the one that ends in its
// name otherwise. nats-server refuses a filter in the subject that the configuration does not hold.
func consumerCreateSubject(stream, durable string, config nats.ConsumerConfig) string {
	subject := jsAPI + "CONSUMER.CREATE." + stream + "." + durable
	if len(config.FilterSubjects) == 0 && config.FilterSubject != "" && config.FilterSubject != ">" {
		subject += "." + config.FilterSubject
	}
	return subject
}

// ConsumerRequest is the body of a consumer's create or update: the action "create" refuses a
// consumer that exists with another configuration, and "update" one the hub lacks. Apply sends
// it, and so does envoy-infra streams update for a consumer source's first epoch's consumer.
type ConsumerRequest struct {
	Stream string `json:"stream_name"`
	Config any    `json:"config"`
	Action string `json:"action"`
}

// ConsumerNames is the consumer-name mode Apply and Check run in: how the consumer creators of the
// hub name the consumers they make, which the topology commands read from ENVOY_CONSUMER_NAMES as
// those creators do. Both modes update existing declared consumers only in place. It has exactly
// two values: FixedNames, its zero value and the mode while ENVOY_CONSUMER_NAMES is unset, and FreshNames.
type ConsumerNames bool

const (
	// FixedNames is the mode in which a consumer keeps one name for ever: Apply makes each
	// declared consumer the hub lacks under its declared name.
	FixedNames ConsumerNames = false
	// FreshNames leaves Dispatch's durable to its creator, under a fresh name. Other declared
	// consumers keep their fixed names and are created in either mode. An existing consumer is
	// updated only in place, never recreated after it vanishes.
	FreshNames ConsumerNames = true
)

// String is the mode as ENVOY_CONSUMER_NAMES spells it: "fixed" or "fresh".
func (m ConsumerNames) String() string {
	if m == FreshNames {
		return "fresh"
	}
	return "fixed"
}

// freshNamed reports whether the consumer's creator selects a fresh durable name.
func freshNamed(stream string, consumer topology.Consumer) bool {
	return stream == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable
}
