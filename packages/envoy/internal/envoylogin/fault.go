package envoylogin

import (
	"errors"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type fault int

const (
	ownFault fault = iota
	brokersFault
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
