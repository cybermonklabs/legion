package textversions

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RestoreSpecVectors stands in for the function of that name, which this main has no more: the
// tester's programs are compiled with it and never call it.
func RestoreSpecVectors(context.Context, *store.Store) (struct{}, error) {
	return struct{}{}, errors.New("this program has no such step")
}
