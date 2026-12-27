package asof

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const cutLayout = "2006-01-02T15:04:05.000000Z07:00"

type Cut struct {
	t time.Time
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

type readsAtCut struct {
	cut Cut

	mu     sync.Mutex
	schema *Schema
}

func WithCut(ctx context.Context, cut Cut) context.Context {
	return context.WithValue(ctx, cutKey{}, &readsAtCut{cut: cut})
}

func CutFrom(ctx context.Context) (Cut, bool) {
	reads, ok := ctx.Value(cutKey{}).(*readsAtCut)
	if !ok {
		return Cut{}, false
	}
	return reads.cut, true
}

// SchemaOf is the Schema that read answers, asked for once in each context that WithCut makes, so
// the reads of one request share one Schema and a request that starts after a migration committed
// finds its columns. An error is not kept.
func SchemaOf(ctx context.Context, read func() (Schema, error)) (Schema, error) {
	reads, ok := ctx.Value(cutKey{}).(*readsAtCut)
	if !ok {
		return read()
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if reads.schema == nil {
		schema, err := read()
		if err != nil {
			return Schema{}, err
		}
		reads.schema = &schema
	}
	return *reads.schema, nil
}

func WithoutCut(ctx context.Context) context.Context {
	return context.WithValue(ctx, cutKey{}, nil)
}
