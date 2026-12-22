package apirefusal

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5/pgconn"
)

// maxChain is the most errors of one chain LogFields names, which also bounds a chain that wraps
// itself.
const maxChain = 16

// RefusalLogFielder is an error that gives the fields of its own a refusal's log line may hold
// (LogFields), as the key and value pairs slog's functions take: each value one its type holds
// apart from the text of the system that failed, which can carry a credential or a caller's words.
// The error types of the packages that call other systems implement it (githubapp's StatusError
// and RateLimitError, cipher's Error), and import nothing of this package to do so.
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

// chain is what LogFields has read of an error and the errors it wraps.
type chain struct {
	types  []string
	fields []any
	// canceled and deadline are whether an error of the chain is context.Canceled and
	// context.DeadlineExceeded, as errors.Is tells.
	canceled, deadline bool
	visited            int
	// seen holds each comparable error visited, so a chain that wraps itself is read once.
	seen map[error]bool
}

// maxVisited bounds the errors a walk reads, so a chain of any shape ends: the types of the first
// maxChain are named, and the rest are read for the sentinels and the typed fields alone.
const maxVisited = 256

// walk reads err and then the errors it wraps, depth first, until the chain ends or the walk has
// read maxVisited errors. errors.Is is not used for the sentinels: it follows a chain that wraps
// itself without end.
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

// is is errors.Is's test of the one error err against target: equal to it, or saying so with an
// Is method. target is comparable, so the comparison does not panic.
func is(err, target error) bool {
	if err == target {
		return true
	}
	matcher, ok := err.(interface{ Is(error) bool })
	return ok && matcher.Is(target)
}

// read adds the fields the one error err gives of its own (RefusalLogFielder), and those of a
// Postgres error, whose type is pgx's and gives none.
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

// add keeps one field, unless the chain already gave its key: the outermost error of a kind
// speaks, as errors.As would find it.
func (c *chain) add(key string, value any) {
	for i := 0; i < len(c.fields); i += 2 {
		if c.fields[i] == key {
			return
		}
	}
	c.fields = append(c.fields, key, value)
}

// addText adds key with text, where text is not empty.
func (c *chain) addText(key, text string) {
	if text != "" {
		c.add(key, text)
	}
}
