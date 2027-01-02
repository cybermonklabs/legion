package apirefusal

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const maxChain = 16

// RefusalLogFielder is an error that gives the fields of its own a refusal's log line may hold
// (LogFields), as the key and value pairs slog's functions take: each value one its type holds
// apart from the text of the system that failed, which can carry a credential or a caller's words.
// An error type that holds what another system answered implements it, and needs no import of
// this package to do so, since an interface is met by its method alone.
type RefusalLogFielder interface {
	RefusalLogFields() []any
}

// LogFields is the structured fields of the log line of a refusal whose cause is err, as the
// key and value pairs slog's functions take. A refusal's log line holds these and never err or
// its text: an error's text is whatever the system that failed wrote, a credential or a caller's
// words among it, and no list of such shapes is complete.
//
// The fields are:
//   - error_types, the Go type of each error of the chain err wraps (Unwrap() error and
//     Unwrap() []error), outermost first, at most maxChain of them;
//   - sentinels, "context.Canceled" and "context.DeadlineExceeded" for each that an error of the
//     chain is or says it is (an Is method), and no field where it finds neither;
//   - the fields each error of the chain gives of its own (RefusalLogFielder), and for
//     pgconn.PgError, pg_code, pg_constraint and pg_table (the SQLSTATE, constraint and table,
//     each only where non-empty); where two errors give one key, the outermost speaks;
//   - site, the file and line of the first caller outside the refusal writers (CallerSite).
//
// A typed error's field that holds text from the system that failed (a message, a body, a detail)
// is never read.
func LogFields(err error) []any {
	var found chain
	found.walk(err)
	fields := make([]any, 0, 8+len(found.fields))
	if len(found.types) > 0 {
		fields = append(fields, "error_types", found.types)
	}
	var sentinels []string
	if found.canceled {
		sentinels = append(sentinels, "context.Canceled")
	}
	if found.deadline {
		sentinels = append(sentinels, "context.DeadlineExceeded")
	}
	if len(sentinels) > 0 {
		fields = append(fields, "sentinels", sentinels)
	}
	fields = append(fields, found.fields...)
	return append(fields, "site", CallerSite())
}

// WarnUnread logs at WARN that what message names failed with err, under fields and LogFields(err). It
// logs nothing once the client of the request that ctx belongs to has left (accesslog.ClientEnded): the
// read ended with its client, so nothing failed.
func WarnUnread(ctx context.Context, err error, message string, fields ...any) {
	if !accesslog.ClientEnded(ctx) {
		slog.Warn(message, append(fields, LogFields(err)...)...)
	}
}

type chain struct {
	types              []string
	fields             []any
	canceled, deadline bool
	visited            int
	seen               map[error]bool
}

const maxVisited = 256

func (c *chain) walk(err error) {
	if err == nil || c.visited >= maxVisited {
		return
	}
	if reflect.ValueOf(err).Comparable() {
		if c.seen[err] {
			return
		}
		if c.seen == nil {
			c.seen = make(map[error]bool)
		}
		c.seen[err] = true
	}
	c.visited++
	if len(c.types) < maxChain {
		c.types = append(c.types, fmt.Sprintf("%T", err))
	}
	c.canceled = c.canceled || is(err, context.Canceled)
	c.deadline = c.deadline || is(err, context.DeadlineExceeded)
	c.read(err)
	switch wrapper := err.(type) {
	case interface{ Unwrap() error }:
		c.walk(wrapper.Unwrap())
	case interface{ Unwrap() []error }:
		for _, wrapped := range wrapper.Unwrap() {
			c.walk(wrapped)
		}
	}
}

func is(err, target error) bool {
	if err == target {
		return true
	}
	matcher, ok := err.(interface{ Is(error) bool })
	return ok && matcher.Is(target)
}

func (c *chain) read(err error) {
	switch typed := err.(type) {
	case RefusalLogFielder:
		pairs := typed.RefusalLogFields()
		for i := 0; i+1 < len(pairs); i += 2 {
			if key, ok := pairs[i].(string); ok {
				c.add(key, pairs[i+1])
			}
		}
	case *pgconn.PgError:
		if typed == nil {
			return
		}
		c.addText("pg_code", typed.Code)
		c.addText("pg_constraint", typed.ConstraintName)
		c.addText("pg_table", typed.TableName)
	}
}

func (c *chain) add(key string, value any) {
	for i := 0; i < len(c.fields); i += 2 {
		if c.fields[i] == key {
			return
		}
	}
	c.fields = append(c.fields, key, value)
}

func (c *chain) addText(key, text string) {
	if text != "" {
		c.add(key, text)
	}
}
