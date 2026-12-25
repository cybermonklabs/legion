package other

import (
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
)

func walkKeptRole(err error) bool {
	var refusal *bus.CopyTooLargeError
	return errors.As(err, &refusal) || errors.Is(err, bus.ErrTooLarge)
}
