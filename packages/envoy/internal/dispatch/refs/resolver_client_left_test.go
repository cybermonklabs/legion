package refs

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestAReaderLogsAFailedReadUnlessItsClientLeft(t *testing.T) {
	database := storetest.Open(t)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	read := func(ctx context.Context) {
		NewReader(ctx, database.Pool, model.Actor{}, "comment", "a-comment", text.Origins{}).Mentions("It follows CORE-1.")
	}

	request := aborttest.Serve(t, func(ctx context.Context) error {
		<-ctx.Done()
		read(ctx)
		return nil
	})
	request.End()
	if err := request.Answer(t, "the read of a request whose client left"); err != nil {
		t.Fatal(err)
	}
	if lines := logged.String(); lines != "" {
		t.Errorf("a read whose client left logged\n%s\nwant nothing", lines)
	}

	stopped, stop := context.WithCancel(t.Context())
	stop()
	read(stopped)
	if lines := logged.Lines("level=ERROR"); strings.Count(lines, "read the issues a text writes bare") != 1 {
		t.Errorf("a read that the server stopped logged\n%s\nwant one ERROR line naming the read", logged.String())
	}
}
