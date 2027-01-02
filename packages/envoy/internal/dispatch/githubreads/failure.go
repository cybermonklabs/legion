package githubreads

import (
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

const failedLine = "dispatch: a GitHub read failed"

// Kind is what sort of failure ended a read. It is empty where the error does not tell.
type Kind string

const (
	NotFound    Kind = "not_found"
	Refused     Kind = "refused"
	RateLimited Kind = "rate_limited"
	NoAnswer    Kind = "no_answer"
	Database    Kind = "database"
)

const (
	failed   = "The read failed."
	inTheLog = ` Its words are in the server's log, in the line "` + failedLine + `".`
)

var publicCauses = map[Kind]string{
	"":          failed + inTheLog,
	NotFound:    "GitHub did not find what the read asked for." + inTheLog,
	Refused:     "GitHub refused a request, or the App lacks the access that the read needs." + inTheLog,
	RateLimited: "A GitHub rate limit stopped the read." + inTheLog,
	NoAnswer:    "GitHub gave no usable answer: none, one of a server error, or one cut short or too large." + inTheLog,
	Database:    "Dispatch's database refused a statement of the read, or was out of reach." + inTheLog,
}

// Failure is the first failure that an attempt met. Cause is its words, which can name an issue, a branch
// or a file of any project.
type Failure struct {
	Kind  Kind
	Cause string
}

// Public is the sentence that anyone may read of the failure.
func (f Failure) Public() string { return publicCauses[f.Kind] }

// PublicCause is a stored cause where it is a sentence of Public. Another text is the words that a server
// of an earlier release stored and did not log, and only that the read failed is told of them.
func PublicCause(stored string) string {
	if slices.Contains(slices.Collect(maps.Values(publicCauses)), stored) {
		return stored
	}
	return failed
}

// Kinder is an error that knows what sort of failure it is.
type Kinder interface {
	error
	FailureKind() Kind
}

type ofKind struct {
	error
	kind Kind
}

func (e *ofKind) Unwrap() error { return e.error }

func (e *ofKind) FailureKind() Kind { return e.kind }

// OfKind is err as a failure of kind, and nil where err is.
func OfKind(kind Kind, err error) error {
	if err == nil {
		return nil
	}
	return &ofKind{error: err, kind: kind}
}

// Unanswered reports whether GitHub gave the read that err ended no usable answer, or a rate limit
// stopped it. A read that its own caller ended is not one of these.
func Unanswered(err error) bool {
	kind := kindOf(err)
	return kind == NoAnswer || kind == RateLimited
}

func failureOf(err error) Failure {
	return Failure{Kind: kindOf(err), Cause: Cause(err.Error())}
}

func kindOf(err error) Kind {
	if known, ok := errors.AsType[Kinder](err); ok {
		return known.FailureKind()
	}
	_, answered := errors.AsType[*pgconn.PgError](err)
	_, connecting := errors.AsType[*pgconn.ConnectError](err)
	if answered || connecting {
		return Database
	}
	return ""
}
