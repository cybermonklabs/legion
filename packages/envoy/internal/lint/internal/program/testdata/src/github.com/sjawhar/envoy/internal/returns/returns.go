package returns // want package:`\Q") internal/returns (declares 18): returns.Built {refusal literal internal/returns.refused, returns 0 built internal/returns.refused or nil}; returns.Sentinel {refusal var internal/returns.errGone, returns 0 var internal/returns.errGone}; returns.Passed {returns 0 (result 0 of call 1), 0 error.Error -> nothing, 1 returns.Built after 0}; returns.Read {pool returns.pool.QueryRow "select title from rows", reads internal/returns.pool, returns 0 (unread call p.QueryRow(ctx, "select title from rows").Scan)}; returns.Wrapped {returns 0 (result 0 of call 0), 0 returns.Sentinel}; returns.Joined {tests var internal/returns.errGone, refusal var internal/returns.errGone, returns 0 (either (result 0 of call 0) var internal/returns.errGone), 0 returns.Built}; returns.Ranged {refusal var internal/returns.errGone, returns 0 (result 0 of call 0) or var internal/returns.errGone or nil, 0 returns.Built}; returns.Fresh {returns 0 inert errors.New}; returns.Formatted {returns 0 inert fmt.Errorf, 0 returns.Sentinel}; returns.Retried {uses 0 calls 0 1 answers, returns 0 nil or (result 0 of a call of param 0), 0 try -> nothing, 1 try -> nothing after 0}; returns.First {returns 0 element of param 0 or nil}; returns.BadIndex {tests var internal/returns.errGone, refusal var internal/returns.errGone, returns 0 outside fmt.Errorf}; returns.PastIndex {tests var internal/returns.errGone, refusal var internal/returns.errGone, returns 0 outside fmt.Errorf}; returns.IndexedWidth {tests var internal/returns.errGone, refusal var internal/returns.errGone, returns 0 outside fmt.Errorf}; returns.CutOff {tests var internal/returns.errGone, refusal var internal/returns.errGone, returns 0 outside fmt.Errorf}; sentinel internal/returns.errGone inert errors.New}\E$`

// Where each error a function returns comes from: an error built, a package-level error, a
// kept function's call (Passed's, through the error it is given), each %w operand of fmt.Errorf
// and each operand of errors.Join, each element of a slice literal a range goes over, a call of a
// func parameter (Retried's) and an element of the variadic parameter (First's). errors.New's and
// a constant fmt.Errorf with no %w (Formatted's) are inert, as is the sentinel errors.New
// declares; a fmt.Errorf whose format holds a directive fmt does not parse is outside, and each of
// its arguments a use of the error, since fmt reads on past such a directive by its own recovery:
// a bad index (BadIndex's), an index past the arguments (PastIndex's), a width after an index
// (IndexedWidth's), and a directive cut off at the end (CutOff's). Any other origin is kept unread
// by its name, among them the Scan of a row a QueryRow answers on a type that is no database
// receiver (Read's), and a result whose every origin is nil is left out.

import (
	"context"
	"errors"
	"fmt"
)

type refused struct{}

func (*refused) Error() string { return "refused" }

var errGone = errors.New("gone")

type row struct{}

func (row) Scan(dest ...any) error { return nil }

type pool struct{}

func (*pool) QueryRow(ctx context.Context, sql string) row { return row{} }

func Built(text string) error {
	if text == "" {
		return &refused{}
	}
	return nil
}

func Sentinel() error { return errGone }

func Passed(err error) error { return Built(err.Error()) }

func Read(ctx context.Context, p *pool) error {
	var title string
	return p.QueryRow(ctx, "select title from rows").Scan(&title)
}

func Wrapped() error { return fmt.Errorf("read %s: %w", "row", Sentinel()) }

func Joined(text string) error { return errors.Join(Built(text), errGone) }

func Ranged(text string) error {
	for _, err := range []error{Built(text), errGone} {
		if err != nil {
			return err
		}
	}
	return nil
}

func Fresh() error { return errors.New("fresh") }

func Formatted(err error) error {
	_ = Sentinel()
	return fmt.Errorf("read: %v", err)
}

func Retried(try func() error) error {
	if err := try(); err == nil {
		return nil
	}
	return try()
}

func First(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func BadIndex() error { return fmt.Errorf("%[x]v: %w", errGone) }

func PastIndex() error { return fmt.Errorf("%[2]v: %w", errGone) }

func IndexedWidth() error { return fmt.Errorf("%[1]2v: %w", errGone) }

func CutOff() error { return fmt.Errorf("%w: 100%", errGone) }
