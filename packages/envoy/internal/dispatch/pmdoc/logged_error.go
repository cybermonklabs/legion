package pmdoc

import (
	"errors"
	"log/slog"
)

// refusalClasses are the particular refusals RefusalClass names a refusal of a document by, the
// most particular first. Each sentinel's message is the program's own words, never a document's.
var refusalClasses = [...]error{
	ErrTablePadding,
	ErrBlockHTML,
	ErrMarkNotAllowed,
	ErrUnknownElement,
	ErrBlockPointer,
	ErrMisreadRendering,
	ErrRenderingRefused,
}

// Refusal is a caller's class of document refusal, matched by sentinel or error type.
// Its class is fixed before an error is seen, so no error message supplies the logged words.
// The zero value names nothing.
type Refusal struct {
	class string
	names func(error) bool
}

// SentinelRefusal names errors matching sentinel by the sentinel's fixed message.
func SentinelRefusal(sentinel error) Refusal {
	return Refusal{class: sentinel.Error(), names: func(err error) bool { return errors.Is(err, sentinel) }}
}

// TypeRefusal names errors whose tree holds E by class, never by E's message or fields.
func TypeRefusal[E error](class string) Refusal {
	return Refusal{class: class, names: func(err error) bool {
		_, held := errors.AsType[E](err)
		return held
	}}
}

// LoggedError logs document refusals by class, leaving out the document text their messages quote.
// Caller-defined refusals supplement this package's classes; other errors retain their messages.
// Errors returned to the writer remain unchanged.
func LoggedError(err error, refusals ...Refusal) slog.Value {
	if class := RefusalClass(err, refusals...); class != "" {
		return slog.StringValue(class)
	}
	return slog.AnyValue(err)
}

// RefusalClass returns the first matching particular class, then a caller's class, then ErrSchema.
// It returns an empty string for other errors and never reads err's message.
func RefusalClass(err error, refusals ...Refusal) string {
	for _, class := range refusalClasses {
		if errors.Is(err, class) {
			return class.Error()
		}
	}
	for _, refusal := range refusals {
		if refusal.names != nil && refusal.names(err) {
			return refusal.class
		}
	}
	if errors.Is(err, ErrSchema) {
		return ErrSchema.Error()
	}
	return ""
}
