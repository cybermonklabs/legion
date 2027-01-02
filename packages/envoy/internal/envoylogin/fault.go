package envoylogin

import (
	"errors"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// fault is whose fault the failure of a look is, as far as the program can tell.
type fault int

const (
	// ownFault is one of this copy, or of its settings.
	ownFault fault = iota
	// brokersFault is an answer of the broker that it cannot say now.
	brokersFault
	// noAnswer is a broker that gives no answer in time. A copy that is slow in asking looks the same to itself.
	noAnswer
)

func faultOf(err error) fault {
	var question *ciphertoken.BrokerRefusal
	var refused *cipherclient.RefusedError
	var unavailable *cipherclient.UnavailableError
	status := 0
	switch {
	case errors.As(err, &question):
		status = question.Status
	case errors.As(err, &refused):
		status = refused.Status
	case errors.As(err, &unavailable):
		status = unavailable.Status
	case errors.Is(err, errBrokerNamesNone):
		return brokersFault
	case errors.Is(err, ciphertoken.ErrNoAnswer), cipherclient.Unanswered(err):
		return noAnswer
	}
	if httpoutage.Is(status) {
		return brokersFault
	}
	return ownFault
}
