<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Package topology reconciles a hub's JetStream stores and consumers with the declaration in
// github.com/sjawhar/envoy/topology. Apply makes missing stores and updates existing settings
// without deleting data or lowering limits; Check compares every key of each store's and
// consumer's configuration with the declaration and changes nothing. Both send the JetStream API's
// requests themselves (Requester) and read the raw configuration nats-server returns. Both take
// declaration rows and a consumer-name mode: in fresh mode Apply creates no declared consumer that
// its creator names afresh (topology.Consumer.FreshlyNamed), and Check reports such a consumer the
// hub lacks as owed to its creator.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Package topology reconciles a hub's JetStream stores and consumers with the declaration in
// github.com/sjawhar/envoy/topology. Apply makes missing stores and updates existing settings
// without deleting data or lowering limits; Check compares every key of each store's and
// consumer's configuration with the declaration and changes nothing. Both send the JetStream API's
// requests themselves (Requester) and read the raw configuration nats-server returns. Both take
// declaration rows and a consumer-name mode: in fresh mode Apply creates no declared consumer, and
// Check reports a missing consumer as owed to its creator.
=======
// Package topology reconciles every declared stream, bucket, object store and consumer with its
// row in github.com/sjawhar/envoy/topology. Apply refuses overlapping subjects before sending a
// request, creates missing stores and updates existing settings without deleting data. Check
// compares every raw configuration key and changes nothing. Rows takes the connected hub's
// copies. In fresh-name mode only Dispatch's durable is left to its creator.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// The error codes of nats-server v2.15.1's answers that Apply, Check and CreateOnly read
// (server/errors.json).
const (
	// errCodeStreamNotFound is JSStreamNotFoundErr, the answer for a stream the hub lacks.
	errCodeStreamNotFound = 10059
	// errCodeConsumerNotFound is JSConsumerNotFoundErr, the answer for a consumer the hub lacks.
	errCodeConsumerNotFound = 10014
	// errCodeConsumerDoesNotExist is JSConsumerDoesNotExist, the answer to an update of a consumer
	// the hub lacks.
	errCodeConsumerDoesNotExist = 10149
	// errCodeStreamNameExists is JSStreamNameExistErr, the answer to a create of a stream the hub
	// holds at other settings.
	errCodeStreamNameExists = 10058
	// errCodeConsumerExists is JSConsumerAlreadyExists, the answer to a create of a consumer the
	// hub holds at other settings.
	errCodeConsumerExists = 10148
	// ErrCodeTemporarilyUnavailable is JSClusterNotAvailErr, "JetStream system temporarily
	// unavailable": the answer a member gives while the store it is asked about has no leader, an
	// answer that a later request can find changed.
	ErrCodeTemporarilyUnavailable = 10008
	// ErrCodeNoSuitablePeers is JSClusterNoPeersErrF, "no suitable peers for placement": the answer
	// to a create of a store of more copies than the hub has servers up, as while one restarts.
	ErrCodeNoSuitablePeers = 10005
)

// isAPIError reports whether err is an answer of the JetStream API with the error code code.
func isAPIError(err error, code uint16) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.ErrCode == code
}

// peerOfflineDescription is the description of nats-server v2.15.4's ErrCodeNoSuitablePeers
// answer whose one reason is a peer offline (selectPeerError.Error,
// server/jetstream_cluster.go:11076-11122).
const peerOfflineDescription = "no suitable peers for placement, peer offline"

// IsMomentary reports whether err is an answer that a later request can find changed, wrapped or
// not, and where err joins errors, as Apply joins its refusals, whether each of them is. Three
// are:
//
//   - ErrCodeNoSuitablePeers whose one reason is a peer offline. nats-server v2.15.4 gives it to a
//     stream create, and to an update that raises a stream's replicas
//     (server/jetstream_cluster.go:11982-11986), while the meta leader holds no statistics of a
//     server it may place on, or while too few of those servers are online (selectPeerGroup,
//     server/jetstream_cluster.go:11299-11303 and 11404-11414). A member resets its record of a
//     peer to one with no statistics when it registers the first route of the peer's route pool,
//     and holds it so until the peer's next STATSZ (addRoute, server/route.go:2397-2414).
//   - ErrCodeTemporarilyUnavailable, which a member gives while the store it is asked about, the
//     meta group's among them, has no leader, until the hub chooses one. A member that comes back
//     after more than one election timeout calls an election as it comes back (runAsFollower and
//     processVoteRequest, server/raft.go of v2.15.4).
//   - An UnansweredRead, which the same election can leave.
//
// Every other reason of ErrCodeNoSuitablePeers, such as insufficient storage, a tag no server holds
// or JetStream not enabled, is not momentary, and neither is any other error beside these answers.
func IsMomentary(err error) bool {
	for err != nil {
		switch held := err.(type) {
		case *UnansweredRead:
			return true
		case *APIError:
			return held.ErrCode == ErrCodeTemporarilyUnavailable ||
				held.ErrCode == ErrCodeNoSuitablePeers && held.Description == peerOfflineDescription
		case interface{ Unwrap() []error }:
			joined := held.Unwrap()
			for _, each := range joined {
				if !IsMomentary(each) {
					return false
				}
			}
			return len(joined) > 0
		case interface{ Unwrap() error }:
			err = held.Unwrap()
		default:
			return false
		}
	}
	return false
}

// requestTimeout bounds each read of the JetStream API that Apply and Check send (readConfig), as
// nats.go v1.55.0's jetstream client bounds each of its own (defaultAPITimeout,
// jetstream/jetstream.go:461): a read whose answer is lost fails after it, though the caller's
// context, envoy-infra topology's among them, has no deadline. A create or an update takes no such
// bound. nats-server answers such a write on a store of more than one copy from the store's leader
// once its group has elected one (processStreamLeaderChange and processConsumerLeaderChange,
// server/jetstream_cluster.go of v2.15.1 and v2.15.3), and an election whose first vote is lost
// waits a random 4 to 9 seconds more (minElectionTimeoutDefault and maxElectionTimeoutDefault,
// server/raft.go), so the answer can come after requestTimeout from a server that made the change.
const requestTimeout = 5 * time.Second

// request sends body on subject through conn within ctx and decodes the answer into answer, unless
// answer is nil. An answer that holds an error object returns it as an *APIError. Only ctx or a
// closed connection ends a request that is never answered: envoy-infra topology's create or update
// ends at the command's interrupt or SIGTERM.
func request(ctx context.Context, conn Requester, subject string, body []byte, answer any) error {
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

// UnansweredRead is a read that no member answered within requestTimeout while the caller's context
// still lasted. During a meta leader election a member that still knows a leader leaves a read of a
// stream it holds no assignment of to that leader, and answers ErrCodeTemporarilyUnavailable only
// once it sees the group as leaderless (jsStreamInfoRequest and isLeaderless,
// server/jetstream_api.go:2092-2098 and server/jetstream_cluster.go:1535-1551 of v2.15.4), so a
// read that comes during the change can get no answer at all while a later one is answered.
type UnansweredRead struct {
	Err error
}

func (e *UnansweredRead) Error() string {
	return fmt.Sprintf("no answer within %s: %v", requestTimeout, e.Err)
}

func (e *UnansweredRead) Unwrap() error { return e.Err }

// errReadBound is the cause readConfig gives its own bound, which tells that bound's end from an
// end of the caller's context.
var errReadBound = errors.New("the read's bound passed")

// readConfig reads the config object of the info answer on subject, a stream's or a consumer's,
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// bounded by requestTimeout within ctx, and reports false, with no error, where the answer is the
// error code missing: a stream or a consumer the hub lacks. A read that bound ends while ctx lasts
// returns an UnansweredRead.
func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (rawConfig, bool, error) {
	bounded, cancel := context.WithTimeoutCause(ctx, requestTimeout, errReadBound)
	defer cancel()
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// and reports false, with no error, where the answer is the error code missing: a stream or a
// consumer the hub lacks.
func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (rawConfig, bool, error) {
=======
// and reports false, with no error, where the answer is the error code missing: a stream or a
// consumer the hub lacks.
func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (rawConfig, uint64, bool, error) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	var answer struct {
		Config rawConfig        `json:"config"`
		State  nats.StreamState `json:"state"`
	}
	err := request(bounded, conn, subject, nil, &answer)
	if isAPIError(err, missing) {
		return nil, 0, false, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && context.Cause(bounded) == errReadBound {
		return nil, false, &UnansweredRead{Err: err}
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// FreshNames is the mode in which a creator gives a consumer a fresh name each time it makes
	// it, and never makes a consumer again under its old name. Dispatch then makes its durable
	// itself, as topology.DispatchCIRevisionsDurable~<nuid> with its selection record, so Apply
	// makes no declared consumer the table marks topology.Consumer.FreshlyNamed. It only updates an
	// existing one in place, never recreating one that vanishes. Check owes such a consumer the hub
	// lacks to Dispatch (Owed) rather than counting it a difference. A declared consumer not so
	// marked keeps its declared name, and Apply and Check take it as in FixedNames.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// FreshNames is the mode in which a creator gives a consumer a fresh name each time it makes
	// it, and never makes a consumer again under its old name. Dispatch then makes its durable
	// itself, as topology.DispatchCIRevisionsDurable~<nuid> with its selection record, so Apply
	// makes no declared consumer. It only updates an existing one in place, never recreating one
	// that vanishes. Check owes a declared consumer the hub lacks to Dispatch (Owed) rather than
	// counting it a difference.
=======
	// FreshNames leaves Dispatch's durable to its creator, under a fresh name. Other declared
	// consumers keep their fixed names and are created in either mode. An existing consumer is
	// updated only in place, never recreated after it vanishes.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
