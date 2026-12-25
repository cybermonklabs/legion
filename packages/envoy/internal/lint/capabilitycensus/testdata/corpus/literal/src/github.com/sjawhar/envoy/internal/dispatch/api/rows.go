package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Literal stops: site stops of a literal's refusals of PARENT_CONTENDED, and a walk stop of one.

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

// corpus: literal/swapped
func (s *server) retrySwapped(name string) error {
	if err := attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved under the first attempt")
		}
		if name == "gone" {
			return errorf(apicode.ParentContended, "the row went away under the first attempt")
		}
		return nil
	}); err != nil {
		return err
	}
	return attempt(func() error {
		if name == "late" {
			return errorf(apicode.ParentContended, "the row moved under the second attempt")
		}
		if name == "lost" {
			return errorf(apicode.ParentContended, "the row went away under the second attempt")
		}
		return nil
	})
}

// corpus: literal/unpinned
func (s *server) retryUnpinned(name string) error {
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

// corpus: literal/walk-stop
func (s *server) retryWalked(name string) error {
	return attempt(func() error {
		if name == "moved" {
			return errorf(apicode.ParentContended, "the row moved at every attempt")
		}
		return nil
	})
}

func (s *server) handleLiteral(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{s.retryWrite(r.Method), s.retryThird(r.Method), s.retryMoved(r.Method), s.retrySwapped(r.Method), s.retryUnpinned(r.Method),
		s.retryWalked(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeLiteral(input string) (*ruleAtCall, error) { return nil, nil }
