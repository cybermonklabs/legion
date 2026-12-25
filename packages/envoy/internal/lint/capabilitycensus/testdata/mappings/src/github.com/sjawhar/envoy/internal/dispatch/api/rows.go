package api

import (
	"errors"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The errors writeHandlerError tests: by a switch on the error, by a type assertion, and through
// matches, which takes the error it tests for from its caller.

var errRowGone = errors.New("the row is gone")

// goneErrors is the error each method answers a removed anchor with.
var goneErrors = map[string]error{http.MethodPost: errRowGone}

var errRowRetired = errors.New("the row is retired")

// retiredErrors is the error each method answers a retired row with.
var retiredErrors = map[string]error{http.MethodPost: errRowRetired}

type rowLockedError struct{}

func (*rowLockedError) Error() string { return "the row is locked" }

// matches tests err for target, the error each of its calls passes.
func matches(err, target error) bool { return errors.Is(err, target) }

// missingFile tests err with a function outside the module.
func missingFile(err error) bool { return os.IsNotExist(err) }

// errSecondAlias is declared before the error it aliases, which is pgx.ErrNoRows.
var errSecondAlias = errFirstAlias

var errFirstAlias = pgx.ErrNoRows

func goneRow(key string) error {
	if key == "gone" {
		return errRowGone
	}
	return nil
}

func lockedRow(key string) error {
	if key == "locked" {
		return &rowLockedError{}
	}
	return nil
}

func retiredRow(key string) error {
	if key == "retired" {
		return errRowRetired
	}
	return nil
}

func aliasedRow(key string) error {
	if key == "aliased" {
		return errSecondAlias
	}
	return nil
}

// handleMain hands each row's error to writeHandlerError; its judge reaches none of them.
func (s *server) handleMain(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Key")
	for _, err := range []error{goneRow(key), lockedRow(key), retiredRow(key), aliasedRow(key), store.Lookup(key), store.Missing(key), store.ReadBatch(key), leasedRow(w, r, key, rowLease{})} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeMain(input string) (*ruleAtCall, error) { return nil, nil }

// handleUnique answers a second insert of one key 409 by the constraint its test names.
func (s *server) handleUnique(w http.ResponseWriter, r *http.Request) {
	err := store.Insert(r.Context(), r.Header.Get("Key"))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "rows_key_key" {
		writeError(w, r, apicode.ProjectExists, "a row of that key exists")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeUnique(input string) (*ruleAtCall, error) { return nil, nil }

// rowLease is the one type of the module that implements the interface literal leasedRow asserts to.
type rowLease struct{}

func (rowLease) refuse(w http.ResponseWriter, r *http.Request, key string) {
	if key == "contended" {
		writeError(w, r, apicode.ParentContended, "the row is contended")
	}
}

// leasedRow calls the method an interface literal declares, which runs rowLease's.
func leasedRow(w http.ResponseWriter, r *http.Request, key string, lease any) error {
	if leased, ok := lease.(interface {
		refuse(http.ResponseWriter, *http.Request, string)
	}); ok {
		leased.refuse(w, r, key)
	}
	return nil
}
