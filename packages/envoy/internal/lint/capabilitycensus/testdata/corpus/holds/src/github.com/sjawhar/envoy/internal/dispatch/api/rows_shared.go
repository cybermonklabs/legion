package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A route stop on a committer two routes share, each of which hands it a read of its own: the
// stop on each route holds the read its own route hands it, and not the other route's.

// corpus: holds/admitted-route-param-at-call
func commitShared(read func() error) error {
	if read != nil {
		return read()
	}
	return nil
}

func readLocked() error {
	return errorf(apicode.PreconditionFailed, "another request holds the row")
}

func (s *server) handleShared(w http.ResponseWriter, r *http.Request) {
	if err := commitShared(nil); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) handleOther(w http.ResponseWriter, r *http.Request) {
	if err := commitShared(readLocked); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeShared(input string) (*ruleAtCall, error) { return nil, nil }

// judgeOther judges the read the other route hands the committer, as its write runs it.
func (s *server) judgeOther(input string) (*ruleAtCall, error) { return nil, readLocked() }
