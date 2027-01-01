package generate

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

// The sign-in servers of a world.
const (
	SignInCookie = "cookie"
	SignInIAP    = "iap"
)

// ServerLog is the handler of a world's servers' log, the recorder's and each side's: it writes to w,
// in the form of Dispatch's own log, each line at warning level or above, and each line whose status is
// a server fault (5xx), such as the access-log line of a request whose handler failed, which follows
// the handler's own line naming the error.
func ServerLog(w io.Writer) slog.Handler {
	return serverLog{next: logging.NewCloudHandler(w)}
}

type serverLog struct {
	next  slog.Handler
	fault bool
}

func (h serverLog) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h serverLog) Handle(ctx context.Context, record slog.Record) error {
	keep := h.fault || record.Level >= slog.LevelWarn
	record.Attrs(func(attr slog.Attr) bool {
		keep = keep || serverFault(attr)
		return !keep
	})
	if !keep {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h serverLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return serverLog{next: h.next.WithAttrs(attrs), fault: h.fault || slices.ContainsFunc(attrs, serverFault)}
}

func (h serverLog) WithGroup(name string) slog.Handler {
	return serverLog{next: h.next.WithGroup(name), fault: h.fault}
}

func serverFault(attr slog.Attr) bool {
	if attr.Key != "status" {
		return false
	}
	switch value := attr.Value.Resolve(); value.Kind() {
	case slog.KindInt64:
		return value.Int64() >= http.StatusInternalServerError
	case slog.KindUint64:
		return value.Uint64() >= http.StatusInternalServerError
	default:
		return false
	}
}
