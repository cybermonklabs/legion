package delivery

import (
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const (
	ciReasonDurableMissing   = "durable_missing"
	ciReasonDurableReplaced  = "durable_replaced"
	ciReasonCreateUnanswered = "create_unanswered"
	ciReasonStreamMissing    = "stream_missing"
	ciReasonRefused          = "refused"
	ciReasonFilterMismatch   = "filter_mismatch"
	ciReasonPositionRead     = "position_read"
	ciReasonOther            = "other"
)

const ciDurableMade = "dispatch ci intake: made the missing durable"

var ciRecreateReasons = map[string]string{
	ciDurableMadeAgain:            ciReasonDurableMissing,
	ciDurableMade:                 ciReasonDurableMissing,
	ciDurableMoved:                ciReasonDurableReplaced,
	ciDurableFoundAfterUnanswered: ciReasonCreateUnanswered,
}

var (
	errCIFilterMismatch = errors.New("the CI durable's filter is not the declared one")
	errCIPositionRead   = errors.New("read the CI position")
)

func ciLaneName(stream string) string {
	switch stream {
	case cievidence.CopiesStream:
		return "copies"
	case cievidence.ReceiptsStream:
		return "receipts"
	}
	return "notifications"
}

func ciBindReason(err error) string {
	var missing *bus.StoreNotMadeError
	var answer *jetstream.APIError
	var topologyAnswer *reconcile.APIError
	switch {
	case errors.Is(err, errCIDurableGone):
		return ciReasonDurableMissing
	case errors.As(err, &missing),
		errors.As(err, &answer) && answer.ErrorCode == jetstream.JSErrCodeStreamNotFound,
		errors.As(err, &topologyAnswer) && topologyAnswer.ErrCode == uint16(jetstream.JSErrCodeStreamNotFound):
		return ciReasonStreamMissing
	case errors.Is(err, bus.ErrPublishDenied):
		return ciReasonRefused
	case errors.Is(err, errCIFilterMismatch):
		return ciReasonFilterMismatch
	case errors.Is(err, errCIPositionRead):
		return ciReasonPositionRead
	}
	return ciReasonOther
}
