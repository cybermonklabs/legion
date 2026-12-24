package docs

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func LoggedFault(err error) slog.Value {
	attrs := make([]slog.Attr, 0, 5)
	if class := RefusalClass(err); class != "" {
		attrs = append(attrs, slog.String("refusal", class))
	}
	var sentinels strings.Builder
	for _, sentinel := range faultSentinels {
		words := sentinel.Error()
		if !isFault(err, sentinel) || strings.Contains(sentinels.String(), words) {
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
	if database := store.ReadSQLState(err).PgError(); database != nil {
		attrs = append(attrs, slog.String("sqlstate", database.Code))
		if database.ConstraintName != "" {
			attrs = append(attrs, slog.String("constraint", database.ConstraintName))
		}
	}
	attrs = append(attrs, slog.Any("types", errorTypes(err)))
	return slog.GroupValue(attrs...)
}

func isFault(err, sentinel error) bool {
	return errors.Is(err, sentinel) || sentinel == context.Canceled && accesslog.CancelRequested(err)
}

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
