package api

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// corpus: nostop/nc3a-inline
func (s *server) handleInline(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Claimed") != "" {
		writeError(w, r, apicode.IssueClaimed, "another session claimed this issue")
		return
	}
}

func (s *server) judgeInline(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleNamed(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{
		refuseNamed(r.Method),
		refuseReached(r.Method),
		missingRow(r.Method),
		missingRowWrapped(r.Method),
		missingRowAlias(r.Method),
		missingRowInStruct(r.Method),
		refuseUnlabeled(r.Method),
		refuseUntagged(r.Method),
	} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeNamed(input string) (*ruleAtCall, error) {
	if err := refuseReached(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: nostop/nc3b-named
func refuseNamed(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// corpus: nostop/admitted
func refuseReached(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// corpus: nostop/errnorows-return
func missingRow(key string) error {
	if key == "hidden" {
		return pgx.ErrNoRows
	}
	return nil
}

// corpus: nostop/errnorows-wrapped
func missingRowWrapped(key string) error {
	if key == "hidden" {
		return fmt.Errorf("read %s: %w", key, pgx.ErrNoRows)
	}
	return nil
}

// corpus: nostop/errnorows-alias
func missingRowAlias(key string) error {
	gone := pgx.ErrNoRows
	if key == "hidden" {
		return gone
	}
	return nil
}

// rowLookup is a read's answer, its error held in a field.
type rowLookup struct{ err error }

// corpus: nostop/errnorows-in-struct
func missingRowInStruct(key string) error {
	lookup := rowLookup{err: pgx.ErrNoRows}
	if key == "hidden" {
		return lookup.err
	}
	return nil
}

// corpus: nostop/ow00-inline-errorf
func (s *server) handleOw00(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Planted") != "" {
		s.writeHandlerError(w, r, errorf(apicode.ProjectScope, "the planted rule refuses this write"))
		return
	}
}

func (s *server) judgeOw00(input string) (*ruleAtCall, error) { return nil, nil }
