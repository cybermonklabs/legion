package docs

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// faultSentinels name common server faults by fixed messages, most particular first.
var faultSentinels = [...]error{
	ErrRoomBehindHead,
	errRoomReloading,
	ErrServiceUnavailable,
	ErrDocumentUnloadable,
	ErrDocumentTooLarge,
	pmdoc.ErrTooManyElements,
	ErrIssueClosed,
	ErrQueueSealed,
	ErrPreconditionBusy,
	pmdoc.ErrPanic,
	context.Canceled,
	context.DeadlineExceeded,
	pgx.ErrNoRows,
	pgx.ErrTooManyRows,
	pgx.ErrTxClosed,
	pgx.ErrTxCommitRollback,
}

// LoggedFault describes a handler's fault without reading any error message or message field.
// Unlike LoggedError it is safe when a document refusal was formatted with %v and lost its chain.
// The group holds the refusal class, known sentinels' fixed messages, Postgres SQLSTATE and
// constraint name, and each error's Go type; database row values are never included.
func LoggedFault(err error) slog.Value {
	attrs := make([]slog.Attr, 0, 5)
	if class := RefusalClass(err); class != "" {
		attrs = append(attrs, slog.String("refusal", class))
	}
	var sentinels strings.Builder
	for _, sentinel := range faultSentinels {
		words := sentinel.Error()
		// A particular room fault includes the service sentinel's words; joined size errors
		// can have identical messages, so logging every match would repeat the same class.
		if !errors.Is(err, sentinel) || strings.Contains(sentinels.String(), words) {
			continue
		}
		if sentinels.Len() > 0 {
			sentinels.WriteString("; ")
		}
		sentinels.WriteString(words)
	}
	if sentinels.Len() > 0 {
		attrs = append(attrs, slog.String("sentinel", sentinels.String()))
	}
	if database := sqlstate.ReadSQLState(err).PgError(); database != nil {
		attrs = append(attrs, slog.String("sqlstate", database.Code))
		if database.ConstraintName != "" {
			attrs = append(attrs, slog.String("constraint", database.ConstraintName))
		}
	}
	attrs = append(attrs, slog.Any("types", errorTypes(err)))
	return slog.GroupValue(attrs...)
}

// errorTypes lists Go types depth first through an error tree, with wrappers before their causes.
// reflect's type names contain nothing from an error's value.
func errorTypes(err error) []string {
	var types []string
	var walk func(error)
	walk = func(link error) {
		for link != nil {
			types = append(types, reflect.TypeOf(link).String())
			if joined, ok := link.(interface{ Unwrap() []error }); ok {
				for _, wrapped := range joined.Unwrap() {
					walk(wrapped)
				}
				return
			}
			link = errors.Unwrap(link)
		}
	}
	walk(err)
	return types
}
