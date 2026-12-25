package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// settleKey is a walk stop whose one refusal Census.Held pins as 409 ISSUE_CLOSED: it makes 409
// PRECONDITION_FAILED in its place.
func (s *server) settleKey(key string) error {
	if key == "held" {
		return errorf(apicode.PreconditionFailed, "another request holds the key")
	}
	return nil
}
