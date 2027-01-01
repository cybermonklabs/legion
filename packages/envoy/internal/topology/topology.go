package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

const jsAPI = "$JS.API."

type APIError struct {
	Code        int    `json:"code"`
	ErrCode     uint16 `json:"err_code"`
	Description string `json:"description"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s (status %d, error code %d)", e.Description, e.Code, e.ErrCode)
}

const (
	errCodeStreamNotFound         = 10059
	errCodeConsumerNotFound       = 10014
	errCodeConsumerDoesNotExist   = 10149
	errCodeStreamNameExists       = 10058
	errCodeConsumerExists         = 10148
	ErrCodeTemporarilyUnavailable = 10008
	ErrCodeNoSuitablePeers        = 10005
)

func isAPIError(err error, code uint16) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.ErrCode == code
}

func answerCode(err error) int {
	var answer *APIError
	if errors.Is(err, bus.ErrStreamNotMade) || !errors.As(err, &answer) {
		return 0
	}
	return int(answer.ErrCode)
}

const peerOfflineDescription = "no suitable peers for placement, peer offline"

func (e *APIError) momentary() bool {
	return e.ErrCode == ErrCodeTemporarilyUnavailable ||
		e.ErrCode == ErrCodeNoSuitablePeers && e.Description == peerOfflineDescription
}

const settledTerm = time.Minute

var errUnsettledLeader = fmt.Errorf("the stream's leader has led it for less than %s", settledTerm)

func IsMomentary(err error) bool {
	for err != nil {
		if err == bus.ErrNotFromLeader || err == errUnsettledLeader {
			return true
		}
		switch held := err.(type) {
		case *UnansweredRead:
			return true
		case *APIError:
			return held.momentary()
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

func write(ctx context.Context, conn Requester, subject string, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	err := request(bounded, conn, subject, body, nil)
	var answer *APIError
	if err == nil || errors.As(err, &answer) || bus.RequestUnsent(err) ||
		errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrNoResponders) {
		return err
	}
	return fmt.Errorf("request %s unanswered or unusable; the write may have been applied: %w", subject, err)
}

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

type heldConfig struct {
	Config  rawConfig              `json:"config"`
	Cluster *jetstream.ClusterInfo `json:"cluster"`
	Now     time.Time              `json:"ts"`
}

func (h heldConfig) fromSettledLeader() bool {
	return h.Cluster.LeaderSince == nil || h.Now.Sub(*h.Cluster.LeaderSince) >= settledTerm
}

type UnansweredRead struct {
	Err error
}

func (e *UnansweredRead) Error() string {
	return fmt.Sprintf("no answer within %s: %v", requestTimeout, e.Err)
}

func (e *UnansweredRead) Unwrap() error { return e.Err }

var errReadBound = errors.New("the read's bound passed")

func readConfig(ctx context.Context, conn Requester, subject string, missing uint16) (heldConfig, bool, int, error) {
	bounded, cancel := context.WithTimeoutCause(ctx, requestTimeout, errReadBound)
	defer cancel()
	var answer heldConfig
	err := request(bounded, conn, subject, nil, &answer)
	code := answerCode(err)
	if code == int(missing) {
		return heldConfig{}, false, code, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && context.Cause(bounded) == errReadBound {
		return heldConfig{}, false, code, &UnansweredRead{Err: err}
	}
	if err != nil {
		return heldConfig{}, false, code, err
	}
	if answer.Config == nil {
		return heldConfig{}, false, code, fmt.Errorf("the answer on %s holds no config", subject)
	}
	return answer, true, code, nil
}

const ownLoginSubject = "$SYS.REQ.USER.INFO"

// OwnAccount asks the server that conn is on for the account conn's login is in.
func OwnAccount(ctx context.Context, conn Requester) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var answer struct {
		Data struct {
			Account string `json:"account"`
		} `json:"data"`
	}
	err := request(bounded, conn, ownLoginSubject, nil, &answer)
	if err == nil && answer.Data.Account == "" {
		err = errors.New("the answer names no account")
	}
	if err != nil {
		return "", fmt.Errorf("ask %s for this login's own account: %w", ownLoginSubject, err)
	}
	return answer.Data.Account, nil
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
