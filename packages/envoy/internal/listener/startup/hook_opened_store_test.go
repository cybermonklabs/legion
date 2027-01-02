package startup

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheCatchUpOfALateHook(t *testing.T) {
	t.Parallel()

	t.Run("runs nothing on the connection the store opened on", func(t *testing.T) {
		t.Parallel()
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := parttest.ConnectOn(t, testnats.URL(t), logger)
		FollowOpenedStore(t.Context(), client, logger, "test store", client.Connection(), func(context.Context, *natsgo.Conn) error {
			t.Error("the hook ran with the store on the client's current connection")
			return nil
		})
	})

	t.Run("tries a failed move again", func(t *testing.T) {
		t.Parallel()
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := parttest.ConnectOn(t, testnats.URL(t), logger)
		opened := client.Connection()
		parttest.ReplaceConnection(t, client)
		start := time.Now()
		fake := clocktest.New(start)
		moved := make(chan *natsgo.Conn, 1)
		tries := 0
		followOpenedStoreOn(t.Context(), client, logger, "test store", opened, func(_ context.Context, conn *natsgo.Conn) error {
			if tries++; tries == 1 {
				return natsgo.ErrTimeout
			}
			moved <- conn
			return nil
		}, fake)
		fake.AwaitArmedAt(t, "the second try", start.Add(time.Second))
		if lines := parttest.Lines(logs.String(), storeMoveFailedLine, map[string]any{"level": "WARN", "store": "test store", "retry_in": "1s"}); len(lines) != 1 {
			t.Fatalf("the failed move logged %d lines naming the store and its wait, want 1:\n%s", len(lines), logs.String())
		}
		fake.Set(start.Add(time.Second))
		if conn := testwait.Receive(t, "the second try to move the store", moved); conn != client.Connection() {
			t.Fatalf("the second try moved the store to %p, want the client's connection %p", conn, client.Connection())
		}
	})

	t.Run("ends on the newest connection when another replacement overtakes it", func(t *testing.T) {
		t.Parallel()
		type catchUp struct{}
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := parttest.ConnectOn(t, testnats.URL(t), logger)
		opened := client.Connection()
		parttest.ReplaceConnection(t, client)
		var storeOn atomic.Pointer[natsgo.Conn]
		overtaken := false
		FollowOpenedStore(context.WithValue(t.Context(), catchUp{}, true), client, logger, "test store", opened, func(ctx context.Context, conn *natsgo.Conn) error {
			if ctx.Value(catchUp{}) != nil && !overtaken {
				overtaken = true
				parttest.ReplaceConnection(t, client)
			}
			storeOn.Store(conn)
			return nil
		})
		if on := storeOn.Load(); on != client.Connection() {
			t.Fatalf("the store ended on %p, want the client's newest connection %p", on, client.Connection())
		}
	})
}
