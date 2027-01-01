package deliveryrank

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestARankReadLogsItsFailureUnlessItsClientLeft(t *testing.T) {
	db := storetest.Open(t)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	begun := make(chan struct{}, 1)
	readOnceEnded := func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			begun <- struct{}{}
			<-ctx.Done()
			_, err := LoadAcross(ctx, tx, []string{"CORE-1"}, everyProject)
			return err
		})
	}

	request := aborttest.Serve(t, readOnceEnded)
	testwait.Receive(t, "the request's transaction to begin", begun)
	request.End()
	if err := request.Answer(t, "the read of a request whose client left"); !errors.Is(err, context.Canceled) {
		t.Errorf("a read whose client left answered %v, want its cancellation", err)
	}
	if lines := logged.Lines("level=ERROR"); lines != "" {
		t.Errorf("a read whose client left logged\n%s\nwant no ERROR line", lines)
	}

	stopped, stop := context.WithCancel(t.Context())
	answered := make(chan error, 1)
	go func() { answered <- readOnceEnded(stopped) }()
	testwait.Receive(t, "the server's own transaction to begin", begun)
	stop()
	if err := testwait.Receive(t, "the read that the server stopped", answered); !errors.Is(err, context.Canceled) {
		t.Errorf("a read that the server stopped answered %v, want its cancellation", err)
	}
	if lines := logged.Lines("level=ERROR"); strings.Count(lines, "read delivery rank candidates") != 1 {
		t.Errorf("a read that the server stopped logged\n%s\nwant one ERROR line naming the read", logged.String())
	}
}
