// Package people reads Dispatch's signed project and hold authority for the login.
// Source verification belongs to accesswire; session-rights comparison belongs to rights.
package people

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// ErrSource identifies stored authority that cannot be authenticated and reopened.
var ErrSource = errors.New("people: the stored access list cannot be read")

// Source binds an authenticated record and its immutable decoded list and bytes to their rights view.
type Source struct {
	Record accesswire.Record
	Body   []byte
	List   accesswire.List
	Rights rights.View
}

// OpenSource authenticates stored authority with the currently configured keys. No failure
// returns an applied rights view. The caller leaves body unchanged while the source is used.
func OpenSource(signed string, body []byte, keys accesswire.Keys) (Source, error) {
	record, err := accesswire.ParseRecord(signed)
	if err != nil {
		return Source{}, fmt.Errorf("%w: %w", ErrSource, err)
	}
	if err := keys.VerifyRecord(record); err != nil {
		return Source{}, fmt.Errorf("%w: %w", ErrSource, err)
	}
	list, err := accesswire.Open(record, body)
	if err != nil {
		return Source{}, fmt.Errorf("%w: %w", ErrSource, err)
	}
	return Source{Record: record, Body: body, List: list, Rights: rights.New(list)}, nil
}
