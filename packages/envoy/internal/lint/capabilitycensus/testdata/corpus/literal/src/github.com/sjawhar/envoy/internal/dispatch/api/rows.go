package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Literal stops: each counts two refusals of PARENT_CONTENDED in one function literal.

func attempt(try func() error) error { return try() }

// corpus: literal/admitted
func (s *server) retryWrite(name string) error {
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		if name == "gone" {
			return errorf(apicode.ParentContended, "the row moved away")
		}
		return nil
	})
}

// corpus: literal/third-refusal
func (s *server) retryThird(name string) error {
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		if name == "gone" {
			return errorf(apicode.ParentContended, "the row moved away")
		}
		if name == "again" {
			return errorf(apicode.ParentContended, "the row moved again")
		}
		return nil
	})
}

// corpus: literal/moved-out
func (s *server) retryMoved(name string) error {
	if name == "gone" {
		return errorf(apicode.ParentContended, "the row moved away")
	}
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		return nil
	})
}

func (s *server) handleLiteral(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{s.retryWrite(r.Method), s.retryThird(r.Method), s.retryMoved(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeLiteral(input string) (*ruleAtCall, error) { return nil, nil }
