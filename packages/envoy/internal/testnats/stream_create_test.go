//go:build unix

package testnats

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/testnkeys"
)

// A bucket create the connection's grant refuses fails the test naming the server's refusal after
// the one send it refused, though the server reports the refusal on the connection and the create
// itself draws no answer.
func TestARefusedBucketCreateFailsNamingTheRefusalAfterItsOneSend(t *testing.T) {
	t.Parallel()
	seed, public := testnkeys.User(t)
	uri := StartNkeyDenied(t, public, "$JS.API.STREAM.CREATE.>")
	conn, err := AwaitConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect as the refused user: %v", err)
	}
	t.Cleanup(conn.Close)
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&Cluster{}).CreateKeyValue(recorder, conn, &natsgo.KeyValueConfig{Bucket: "DENIED"})
	}()
	// A refusal read as no answer is sent again until the shared wait gives up, and the create then
	// fails naming that give-up; the refusal read as the answer ends the create after its one send.
	receive(t, boundOf(t), "the refused create to fail", done)
	for _, want := range []string{"create KV bucket DENIED: ", `Permissions Violation for Publish to "$JS.API.STREAM.CREATE.KV_DENIED"`} {
		if !strings.Contains(recorder.message, want) {
			t.Errorf("the refused create failed with %q, want it to name %q", recorder.message, want)
		}
	}
}
