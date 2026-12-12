package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/jsapitap"
)

// RecordJSAPI opens a connection of its own and starts a recorder before returning.
// Call it before starting the programs whose CustomInboxPrefix values prefixes names.
// Cleanup closes the recorder before its connection; either setup error fails the test.
func RecordJSAPI(t testing.TB, serverURL string, prefixes ...string) *jsapitap.Recorder {
	t.Helper()
	conn, err := nats.Connect(serverURL, nats.Name(t.Name()+" API recorder"), nats.NoReconnect())
	if err != nil {
		t.Fatalf("connect the JetStream API recorder: %v", err)
	}
	t.Cleanup(conn.Close)
	recorder, err := jsapitap.New(conn, prefixes...)
	if err != nil {
		t.Fatalf("start the JetStream API recorder: %v", err)
	}
	t.Cleanup(func() {
		if err := recorder.Close(); err != nil {
			t.Errorf("close the JetStream API recorder: %v", err)
		}
	})
	return recorder
}
