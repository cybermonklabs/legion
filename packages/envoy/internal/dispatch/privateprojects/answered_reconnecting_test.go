//go:build unix

package privateprojects

import (
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const jetStreamNotEnabled = "jetstream not enabled for account"

//nolint:paralleltest // it sets bus.BeforeAnsweredStateReadForTest and bus.LifeEndGateForTest, which every bus call in the process reads
func TestAnOpenTheServerAnswersWhileNATSReconnectsReadsAsFailedNotAsAWaitForNATS(t *testing.T) {
	_, uri := testnats.StartConfig(t, "", nil, true)
	responder, err := nats.Connect(uri, nats.Name("stream-info-answers"))
	require.NoError(t, err)
	t.Cleanup(responder.Close)
	answer := []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10039,"description":"` + jetStreamNotEnabled + `"}}`)
	_, err = responder.Subscribe("$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket, func(msg *nats.Msg) { _ = msg.Respond(answer) })
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	name := "private-projects-answered-" + t.Name()
	bucket, err := envoybus.ConnectPrivateProjects(name, []string{hold.URL()}, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "the writer's connection to come up", bucket.Connected)

	var own atomic.Pointer[nats.Conn]
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	t.Cleanup(bus.BeforeAnsweredStateReadForTest(func(conn *nats.Conn) {
		if !strings.HasPrefix(conn.Opts.Name, name) || !own.CompareAndSwap(nil, conn) {
			return
		}
		<-letGo
	}))
	var gateClosed atomic.Bool
	opened := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(opened) })
	t.Cleanup(openGate)
	t.Cleanup(bus.LifeEndGateForTest(func(conn *nats.Conn) {
		if gateClosed.Load() && conn == own.Load() {
			<-opened
		}
	}))

	logs := &logtest.Buffer{}
	writer := &Writer{Bucket: bucket, Logger: slog.New(slog.NewTextHandler(logs, nil))}
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		writer.pass(testwait.Context(t))
	}()
	conn := testwait.UntilBeforeAnswer(t, "the open's answer to reach the bus's read of the writer's connection's state", "the pass", passed, func() (*nats.Conn, bool) {
		conn := own.Load()
		return conn, conn != nil
	})
	gateClosed.Store(true)
	hold.Cut()
	testwait.Until(t, "the writer's connection to read reconnecting once the hub was cut", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.RECONNECTING
	})
	release()
	testwait.Receive(t, "the pass to end", passed)
	openGate()
	hold.Restore()

	switch {
	case writer.state == waitingForNATS:
		t.Fatalf("a pass whose open the server answered (%s, 10039) while the connection read as reconnecting came to waitingForNATS, want failed: the server answered the open, so the pass does not wait for NATS; the pass logged:\n%s", jetStreamNotEnabled, logs.String())
	case writer.state != failed:
		t.Fatalf("a pass whose open the server answered (%s, 10039) while the connection read as reconnecting came to outcome %d, want failed (%d); the pass logged:\n%s", jetStreamNotEnabled, writer.state, failed, logs.String())
	case !strings.Contains(logs.Lines("was not brought up to date"), jetStreamNotEnabled):
		t.Fatalf("the pass failed on something other than the server's answer (%s), such as a loss with the connection; the pass logged:\n%s", jetStreamNotEnabled, logs.String())
	}
}
