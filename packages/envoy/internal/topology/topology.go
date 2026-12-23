// Package topology reconciles a hub's JetStream stores and consumers with the declaration in
// github.com/sjawhar/envoy/topology. Apply makes missing stores and updates existing settings
// without deleting data or lowering limits; Check compares every key of each store's and
// consumer's configuration with the declaration and changes nothing. Both send the JetStream API's
// requests themselves (Requester) and read the raw configuration nats-server returns. Both take
// declaration rows and a consumer-name mode: in fresh mode Apply creates no declared consumer that
// its creator names afresh (topology.Consumer.FreshlyNamed), and Check reports such a consumer the
// hub lacks as owed to its creator.
package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// Requester sends one request of the JetStream API and returns its answer, as *nats.Conn's
// RequestWithContext does. Apply and Check send each request through it, so the answers arrive
// under its connection's inbox prefix (nats.CustomInboxPrefix).
type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

const jsAPI = "$JS.API."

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
	errCodeStreamNotFound       = 10059
	errCodeConsumerNotFound     = 10014
	errCodeConsumerDoesNotExist = 10149
	errCodeStreamNameExists     = 10058
	errCodeConsumerExists       = 10148
	// ErrCodeTemporarilyUnavailable is JSClusterNotAvailErr, "JetStream system temporarily
	// unavailable": the answer a member gives while the store it is asked about has no leader, an
	// answer that a later request can find changed.
	ErrCodeTemporarilyUnavailable = 10008
	// ErrCodeNoSuitablePeers is JSClusterNoPeersErrF, "no suitable peers for placement": the answer
	// to a create of a store of more copies than the hub has servers up, as while one restarts.
	ErrCodeNoSuitablePeers = 10005
)

func isAPIError(err error, code uint16) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.ErrCode == code
}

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

const requestTimeout = 5 * time.Second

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

var errReadBound = errors.New("the read's bound passed")

func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (rawConfig, bool, error) {
	bounded, cancel := context.WithTimeoutCause(ctx, requestTimeout, errReadBound)
	defer cancel()
	var answer struct {
		Config rawConfig `json:"config"`
	}
	err := request(bounded, conn, subject, nil, &answer)
	if isAPIError(err, missing) {
		return nil, false, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && context.Cause(bounded) == errReadBound {
		return nil, false, &UnansweredRead{Err: err}
	}
	if err != nil {
		return nil, false, err
	}
	if answer.Config == nil {
		return nil, false, fmt.Errorf("the answer on %s holds no config", subject)
	}
	return answer.Config, true, nil
}

func legacyConfig[C any](held rawConfig) (C, error) {
	var config C
	data, err := json.Marshal(held)
	if err != nil {
		return config, err
	}
	err = json.Unmarshal(data, &config)
	return config, err
}

func configObject(config any) (rawConfig, error) {
	data, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	var object rawConfig
	err = json.Unmarshal(data, &object)
	return object, err
}

func streamInfoSubject(stream string) string   { return jsAPI + "STREAM.INFO." + stream }
func streamCreateSubject(stream string) string { return jsAPI + "STREAM.CREATE." + stream }
func streamUpdateSubject(stream string) string { return jsAPI + "STREAM.UPDATE." + stream }
func consumerInfoSubject(stream, durable string) string {
	return jsAPI + "CONSUMER.INFO." + stream + "." + durable
}

func consumerCreateSubject(stream, durable string, config nats.ConsumerConfig) string {
	subject := jsAPI + "CONSUMER.CREATE." + stream + "." + durable
	if len(config.FilterSubjects) == 0 && config.FilterSubject != "" && config.FilterSubject != ">" {
		subject += "." + config.FilterSubject
	}
	return subject
}

type consumerRequest struct {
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
	// FreshNames is the mode in which a creator gives a consumer a fresh name each time it makes
	// it, and never makes a consumer again under its old name. Dispatch then makes its durable
	// itself, as topology.DispatchCIRevisionsDurable~<nuid> with its selection record, so Apply
	// makes no declared consumer the table marks topology.Consumer.FreshlyNamed. It only updates an
	// existing one in place, never recreating one that vanishes. Check owes such a consumer the hub
	// lacks to Dispatch (Owed) rather than counting it a difference. A declared consumer not so
	// marked keeps its declared name, and Apply and Check take it as in FixedNames.
	FreshNames ConsumerNames = true
)

// String is the mode as ENVOY_CONSUMER_NAMES spells it: "fixed" or "fresh".
func (m ConsumerNames) String() string {
	if m == FreshNames {
		return "fresh"
	}
	return "fixed"
}
