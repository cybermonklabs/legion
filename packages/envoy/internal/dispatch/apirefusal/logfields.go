package apirefusal

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// The packages and types whose fields LogFields reads. It reads them by name, through reflect,
// and never imports them: this package stays a leaf, and the types it names keep their text in
// the fields it does not read.
const (
	pgconnPackage    = "github.com/jackc/pgx/v5/pgconn"
	githubappPackage = "github.com/sjawhar/envoy/internal/dispatch/githubapp"
	cipherPackage    = "github.com/sjawhar/envoy/internal/dispatch/cipher"
)

// maxChain is the most errors of one chain LogFields names, which also bounds a chain that wraps
// itself.
const maxChain = 16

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
//   - the fields of the typed errors Dispatch knows, the first of each kind in the chain: for
//     pgconn.PgError, pg_code, pg_constraint and pg_table (the SQLSTATE, constraint and table,
//     each only where non-empty); for githubapp.StatusError and githubapp.RateLimitError,
//     upstream_status, and for the second also rate_limit_wait_ms, rate_limit_scope and
//     rate_limit_held; for cipher.Error, upstream_status and upstream_code;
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
	value := reflect.ValueOf(err)
	if value.Comparable() {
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
	c.read(value)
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

// read adds the safe fields of the error value, when it is one of the typed errors LogFields
// names. It matches the type by package path and name, and reads a field only by its name and
// kind, so a type that changes shape adds nothing.
func (c *chain) read(value reflect.Value) {
	if value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return
	}
	typ := value.Type()
	switch typ.PkgPath() {
	case pgconnPackage:
		if typ.Name() == "PgError" {
			c.addText("pg_code", value, "Code")
			c.addText("pg_constraint", value, "ConstraintName")
			c.addText("pg_table", value, "TableName")
		}
	case githubappPackage:
		switch typ.Name() {
		case "StatusError":
			c.addInt("upstream_status", value, "Status")
		case "RateLimitError":
			c.addInt("upstream_status", value, "Status")
			if wait, ok := intField(value, "Wait"); ok {
				c.add("rate_limit_wait_ms", time.Duration(wait).Milliseconds())
			}
			c.addText("rate_limit_scope", value, "Scope")
			if held := value.FieldByName("Held"); held.Kind() == reflect.Bool {
				c.add("rate_limit_held", held.Bool())
			}
		}
	case cipherPackage:
		if typ.Name() == "Error" {
			c.addInt("upstream_status", value, "Status")
			c.addText("upstream_code", value, "Code")
		}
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

// addText adds the string field name of the struct value, where it is a non-empty string.
func (c *chain) addText(key string, value reflect.Value, name string) {
	if field := value.FieldByName(name); field.Kind() == reflect.String && field.Len() > 0 {
		c.add(key, field.String())
	}
}

// addInt adds the integer field name of the struct value.
func (c *chain) addInt(key string, value reflect.Value, name string) {
	if n, ok := intField(value, name); ok {
		c.add(key, n)
	}
}

// intField is the integer field name of the struct value, and false where it has none.
func intField(value reflect.Value, name string) (int64, bool) {
	field := value.FieldByName(name)
	switch field.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return field.Int(), true
	}
	return 0, false
}

// forwarders are the functions, by name, that write a refusal on behalf of their caller, so the
// site a refusal's log names is their caller's: the writers of api, and identity.WriteError. Every
// function of this package is one.
var forwarders = []string{"writeVersionedError", "writeError", "writeErrorAt", "writeHandlerError", "WriteError"}

// packagePrefix starts the name of each function of this package, as the runtime names it.
var packagePrefix = reflect.TypeFor[Version]().PkgPath() + "."

// CallerSite is the file and line of the first caller outside this package and the forwarders:
// the handler or helper that wrote the refusal, which a log line names so the refusal's source is
// found without the text of any error. It is "unknown" where the stack holds no such caller.
func CallerSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !writesForItsCaller(frame.Function) {
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// writesForItsCaller reports whether the function, as the runtime names it, is one of this
// package's or a forwarder.
func writesForItsCaller(function string) bool {
	if strings.HasPrefix(function, packagePrefix) {
		return true
	}
	short := function[strings.LastIndex(function, ".")+1:]
	for _, name := range forwarders {
		if short == name {
			return true
		}
	}
	return false
}
