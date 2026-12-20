package refusals // want package:`\Q") internal/dispatch/access (declares 1) | internal/dispatch/api/apicode (declares 3, codes IssueClosed=both("ISSUE_CLOSED" "409") Moved=renamed("OLD_NAME" "400" "NEW_NAME") Computed=both("" "400")) | internal/refusals (declares 19, imports internal/dispatch/access internal/dispatch/api/apicode): refusals.Wrapped.Unwrap {renders, unwraps internal/refusals.Wrapped, refusal var internal/refusals.ErrSealed, returns 0 var internal/refusals.ErrSealed}; refusals.Builds {refusal literal internal/refusals.LockedError, refusal literal internal/refusals.ValueError, refusal conversion internal/refusals.CodeError, returns 0 built internal/refusals.LockedError or built internal/refusals.ValueError or built internal/refusals.CodeError}; refusals.Uses {tests var internal/refusals.ErrSealed, refusal var internal/refusals.ErrSealed, returns 0 nil or var internal/refusals.ErrSealed}; refusals.Tests {tests type internal/refusals.LockedError, tests type internal/refusals.LockedError, tests var internal/refusals.ErrSealed, refusal var internal/refusals.ErrSealed}; refusals.Code {takes code, code internal/dispatch/api/apicode.IssueClosed, code internal/dispatch/api/apicode.IssueClosed, returns 0 param 0 or code internal/dispatch/api/apicode.IssueClosed}; refusals.Reads {pool refusals.Rows.Query unread, reads internal/refusals.Rows, reads internal/refusals.Queryer, returns 0 (unread call internal/refusals.Row.Scan error), 0 refusals.Queryer.QueryRow -> nothing, 1 refusals.Row.Scan -> nothing after 0}; refusals.Covers {access access.CredentialCovers}; refusals.Write {takes writer, status WriteHeader 409, 0 http.ResponseWriter.WriteHeader -> nothing}; refusals.Gate {}; refusals.Gate.func@109 {returns 0 (unread call inner error), 0 inner -> refusals.Gate.func@110, 1 refusals.Gate.func@111 go}; refusals.Gate.func@110 {in refusals.Gate.func@109, refusal var internal/refusals.ErrSealed, returns 0 var internal/refusals.ErrSealed}; refusals.Gate.func@111 {in refusals.Gate.func@109, goes, refusal var internal/refusals.ErrSealed}; type refusals.Wrapped {Unwrap}; store internal/refusals@internal/refusals/refusals.go:110:3.inner {refusals.Gate.func@110}; sentinel internal/refusals.ErrSealed inert errors.New}\E$`

// What the capability census reads of each function: the errors it builds, converts to, returns
// or tests, the API codes it names or takes, the rows it reads, the access predicate it calls,
// the writer it takes, the shape of a method that renders an error, and the literals it holds. A
// function that holds any of these is kept, and so is one whose literal does, though it calls
// nothing; an error compared or tested is no use of it, and a value of a type that is no error,
// or a slice of an error type, is no error built.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var ErrSealed = errors.New("sealed")

type LockedError struct{ Holder string }

func (e *LockedError) Error() string { return e.Holder }

type ValueError struct{}

func (ValueError) Error() string { return "value" }

type CodeError int

func (CodeError) Error() string { return "code" }

type Plain struct{}

type Wrapped struct{}

func (Wrapped) Error() string { return "wrapped" }

func (Wrapped) Unwrap() error { return ErrSealed }

func Builds(n int) error {
	_ = Plain{}
	_ = []LockedError{}
	switch n {
	case 0:
		return &LockedError{Holder: "h"}
	case 1:
		return ValueError{}
	}
	return CodeError(n)
}

func Uses(err error) error {
	if err == ErrSealed || errors.Is(err, ErrSealed) {
		return nil
	}
	switch err {
	case ErrSealed:
		return nil
	}
	return ErrSealed
}

func Tests(err error) bool {
	var locked *LockedError
	return errors.As(err, &locked) || is[*LockedError](err) || fmt.Sprint(ErrSealed) == ""
}

func is[T error](err error) bool {
	var target T
	return errors.As(err, &target)
}

func Code(code apicode.Code) apicode.Code {
	if code == apicode.IssueClosed {
		return code
	}
	return apicode.IssueClosed
}

type Queryer interface {
	QueryRow(ctx context.Context, id int) Row
}

type Row interface{ Scan(dest ...any) error }

type Rows struct{}

func (Rows) Query(ctx context.Context, id int) error { return nil }

// Values' Query takes no context, as a URL's does: it reads no row.
type Values struct{}

func (Values) Query() string { return "" }

func Reads(q Queryer) error {
	ctx := context.Background()
	_ = Values{}.Query()
	_ = Rows{}.Query(ctx, 1)
	return q.QueryRow(ctx, 2).Scan()
}

func Covers(project string) bool { return access.CredentialCovers(project) }

func Write(w http.ResponseWriter) { w.WriteHeader(http.StatusConflict) }

func Gate() func() error {
	return func() error {
		inner := func() error { return ErrSealed }
		go func() { _ = ErrSealed }()
		return inner()
	}
}
