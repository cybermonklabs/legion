package asof

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const cutLayout = "2006-01-02T15:04:05.000000Z07:00"

type Cut struct {
	t               time.Time
	workflowRecords bool
}

func ParseCut(raw string) (Cut, error) {
	if strings.Contains(raw, ",") {
		return Cut{}, &InvalidError{Value: raw, Err: errCommaFraction}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return Cut{}, &InvalidError{Value: raw, Err: err}
	}
	cut := CutAt(parsed)
	if cut.t.Year() < 1 {
		return Cut{}, &InvalidError{Value: raw, Err: errYearBeforeOne}
	}
	return cut, nil
}

var (
	errCommaFraction = errors.New("a comma comes before the fraction of a second, and RFC 3339 allows only a period")
	errYearBeforeOne = errors.New("the time in UTC is before the year 1, which PostgreSQL does not read as a timestamptz literal")
)

func CutAt(instant time.Time) Cut {
	return Cut{t: instant.UTC().Truncate(time.Microsecond)}
}

func (c Cut) Time() time.Time { return c.t }

func (c Cut) String() string { return c.t.Format(cutLayout) }

func (c Cut) Literal() string { return "'" + c.String() + "'::timestamptz" }

type InvalidError struct {
	Value string
	Err   error
}

func (e *InvalidError) Error() string {
	return fmt.Sprintf("as_of %q is not an RFC 3339 time with a date, a time and an offset, such as 2026-11-10T00:00:00Z: "+
		"a period comes before a fraction of a second, and the time in UTC is in the year 0001 or later", e.Value)
}

func (e *InvalidError) Unwrap() error { return e.Err }

type cutKey struct{}

// WithCut returns ctx carrying cut. A pool under the cut decorator (Decorate) binds every
// statement it sends under ctx, or under a context derived from it, to cut.
func WithCut(ctx context.Context, cut Cut) context.Context {
	return context.WithValue(ctx, cutKey{}, cut)
}

func CutFrom(ctx context.Context) (Cut, bool) {
	cut, ok := ctx.Value(cutKey{}).(Cut)
	return cut, ok
}

// WithoutCut returns ctx carrying no cut, for work under a request at a cut that is of the present:
// who may read, whether the cut can be answered (store.TextVersionsAt), or a write the request
// makes. The decorator passes its statements on unbound.
func WithoutCut(ctx context.Context) context.Context {
	return context.WithValue(ctx, cutKey{}, nil)
}
