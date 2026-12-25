package api

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// Drops stops whose own call of themselves (depth > 0) is the caller that carries their error
// on, each by one form, so the form and the stop share one span.

var errSettleShort = errors.New("the settlement fell short")

// corpus: drops/nc19-own-return
func readBlocks(ctx context.Context, text string) (int, error) {
	count, err := parseCount(text)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		return 0, err
	}
	return count, nil
}

// corpus: drops/nc20-callers-return
func (s *server) settleReturns(depth int) error {
	if depth > 0 {
		return s.settleReturns(depth - 1)
	}
	return errSettleShort
}

// corpus: drops/ow01-wrap-w
func (s *server) settleWrapped(depth int) error {
	if depth > 0 {
		return fmt.Errorf("settle again: %w", s.settleWrapped(depth-1))
	}
	return errSettleShort
}

// corpus: drops/ow02-errors-join
func (s *server) settleJoined(depth int) error {
	if depth > 0 {
		return errors.Join(s.settleJoined(depth - 1))
	}
	return errSettleShort
}

// corpus: drops/ow03-assign-then-return
func (s *server) settleAssigned(depth int) error {
	if depth > 0 {
		kept := s.settleAssigned(depth - 1)
		return kept
	}
	return errSettleShort
}

// corpus: drops/ow04-struct-field
func (s *server) settleBuilt(depth int) error {
	if depth > 0 {
		held := struct{ err error }{s.settleBuilt(depth - 1)}
		return held.err
	}
	return errSettleShort
}

// corpus: drops/ow05-closure
func (s *server) settleClosure(depth int) error {
	if depth > 0 {
		err := s.settleClosure(depth - 1)
		get := func() error { return err }
		return get()
	}
	return errSettleShort
}

// corpus: drops/ow08-errgroup
func (s *server) settleGroup(depth int) error {
	if depth > 0 {
		var group errgroup.Group
		group.Go(func() error { return s.settleGroup(depth - 1) })
		return group.Wait()
	}
	return errSettleShort
}

// corpus: drops/ow06-defer-named-result
func (s *server) settleDeferred(depth int) (err error) {
	if depth > 0 {
		inner := s.settleDeferred(depth - 1)
		defer func() { err = inner }()
		return nil
	}
	return errSettleShort
}

// corpus: drops/ow09-type-switch
func (s *server) settleSwitched(depth int) error {
	if depth > 0 {
		switch typed := s.settleSwitched(depth - 1).(type) {
		case *apiError:
			return typed
		}
		return nil
	}
	return errorf(apicode.IssueClosed, "the issue is closed")
}

// corpus: drops/type-assertion
func (s *server) settleAsserted(depth int) error {
	if depth > 0 {
		if typed, ok := s.settleAsserted(depth - 1).(*apiError); ok {
			return typed
		}
		return nil
	}
	return errorf(apicode.IssueClosed, "the issue is closed")
}

// corpus: drops/nc22-errors-as-own-type
func (s *server) settleAsOwn(depth int) error {
	if depth > 0 {
		var refusal *apiError
		if errors.As(s.settleAsOwn(depth-1), &refusal) {
			return refusal
		}
		return nil
	}
	return errorf(apicode.IssueClosed, "the issue is closed")
}

// corpus: drops/nc23-errors-as-other-type
func (s *server) settleAsOther(depth int) error {
	if depth > 0 {
		var foreign *plantstore.ForeignError
		if errors.As(s.settleAsOther(depth-1), &foreign) {
			return foreign
		}
		return nil
	}
	return &plantstore.ForeignError{Project: "other"}
}

// corpus: drops/errors-is-returns-other
func (s *server) settleIsOther(depth int) error {
	if depth > 0 {
		if errors.Is(s.settleIsOther(depth-1), errSettleShort) {
			return errorf(apicode.IssueClosed, "the issue is closed")
		}
		return nil
	}
	return errSettleShort
}

// corpus: drops/named-result-bare-return
func (s *server) settleNamed(depth int) (err error) {
	if depth > 0 {
		err = s.settleNamed(depth - 1)
		return
	}
	return errSettleShort
}

// corpus: drops/method-value
func (s *server) settleMethodValue(depth int) error {
	if depth > 0 {
		next := s.settleMethodValue
		return next(depth - 1)
	}
	return errSettleShort
}

// settler is a settlement called through an interface.
type settler interface{ settleThrough(depth int) error }

// corpus: drops/interface-call
func (s *server) settleThrough(depth int) error {
	if depth > 0 {
		var through settler = s
		return through.settleThrough(depth - 1)
	}
	return errSettleShort
}
