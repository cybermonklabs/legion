package logging

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type byteLog struct {
	logtest.Buffer
}

func (l *byteLog) Bytes() []byte { return []byte(l.String()) }

type stamped struct {
	slog.Handler
	at time.Time
}

func (h stamped) Handle(ctx context.Context, record slog.Record) error {
	record.Time = h.at
	return h.Handler.Handle(ctx, record)
}

func (h stamped) WithAttrs(attrs []slog.Attr) slog.Handler {
	return stamped{h.Handler.WithAttrs(attrs), h.at}
}

func (h stamped) WithGroup(name string) slog.Handler { return stamped{h.Handler.WithGroup(name), h.at} }
