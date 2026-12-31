package logread

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestOnlyAFewErrorsEndTheReading(t *testing.T) {
	for _, err := range []error{jetstream.ErrStreamNotFound, nats.ErrPermissionViolation, nats.ErrConnectionClosed, errStoredHeader} {
		if !oneOf(err, endings) {
			t.Errorf("the reading goes on after %v", err)
		}
	}
	for _, err := range []error{
		jetstream.ErrNoHeartbeat, jetstream.ErrConsumerDeleted, jetstream.ErrConsumerNotFound, jetstream.ErrConsumerLeadershipChanged, jetstream.ErrServerShutdown,
		jetstream.ErrBatchCompleted, jetstream.ErrBadRequest, jetstream.ErrPinIDMismatch, nats.ErrNoResponders, errDeliveryOrder,
		&jetstream.APIError{Code: 503, ErrorCode: 10008}, &jetstream.APIError{Code: 500, ErrorCode: 10028}, errors.New("nats: something new"),
	} {
		if oneOf(err, endings) {
			t.Errorf("%v ends the reading", err)
		}
	}
}
