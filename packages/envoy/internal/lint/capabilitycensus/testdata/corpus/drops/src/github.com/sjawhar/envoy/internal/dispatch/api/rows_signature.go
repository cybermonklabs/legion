package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// Drops stops whose signature carries an error out, each by one form of its type, and the
// admitted shape: a function that answers a plain value and logs its own error.

// blocksFormat is a variable, so the census cannot read what parseCount's error carries: it could
// wrap a mapped refusal. The drops rows test where that error goes, not what it is.
var blocksFormat = "no blocks in %q"

func parseCount(text string) (int, error) {
	if text == "" {
		return 0, fmt.Errorf(blocksFormat, text)
	}
	return len(text), nil
}

// corpus: drops/admitted
func countLogged(ctx context.Context, text string) int {
	count, err := parseCount(text)
	if err != nil {
		slog.WarnContext(ctx, "count the blocks", "error", err)
		return 0
	}
	return count
}

// corpus: drops/returns-error
func settleError(text string) error {
	_, err := parseCount(text)
	return err
}

// corpus: drops/returns-code
func settleCode(text string) apicode.Code {
	if _, err := parseCount(text); err != nil {
		return apicode.IssueClosed
	}
	return apicode.Code{}
}

// corpus: drops/returns-concrete-error
func settleConcrete(text string) *plantstore.ForeignError {
	if _, err := parseCount(text); err != nil {
		return &plantstore.ForeignError{Project: text}
	}
	return nil
}

// corpus: drops/takes-writer
func settleWriter(w http.ResponseWriter, text string) int {
	count, err := parseCount(text)
	if err != nil {
		slog.Warn("count the blocks", "error", err)
	}
	return count
}

// corpus: drops/func-param-error
func settleWithCallback(text string, done func() error) int {
	count, err := parseCount(text)
	if err != nil {
		slog.Warn("count the blocks", "error", err)
	}
	return count
}

// corpus: drops/chan-param-error
func settleWithChannel(text string, errs chan error) int {
	count, err := parseCount(text)
	if err != nil {
		slog.Warn("count the blocks", "error", err)
	}
	return count
}

type settleOutcome struct {
	count int
	err   error
}

// corpus: drops/struct-field-result
func settleStruct(text string) settleOutcome {
	count, err := parseCount(text)
	return settleOutcome{count: count, err: err}
}

// corpus: drops/slice-element-result
func settleSlice(text string) []error {
	_, err := parseCount(text)
	return []error{err}
}

// corpus: drops/map-key-result
func settleMapKey(text string) map[error]struct{} {
	_, err := parseCount(text)
	return map[error]struct{}{err: {}}
}

// corpus: drops/pointer-result
func settlePointer(text string) *error {
	_, err := parseCount(text)
	return &err
}

// corpus: drops/func-result
func settleFunc(text string) func() error {
	_, err := parseCount(text)
	return func() error { return err }
}

// corpus: drops/chan-result
func settleChan(text string) chan error {
	_, err := parseCount(text)
	errs := make(chan error, 1)
	errs <- err
	return errs
}

// corpus: drops/any-result
func settleAny(text string) any {
	_, err := parseCount(text)
	return err
}

// corpus: drops/route-returns-error
func settleRouted(text string) error {
	_, err := parseCount(text)
	return fmt.Errorf("settle %s: %w", text, err)
}
