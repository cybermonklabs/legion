package testnats

import (
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStopNamesAConsumerSaveThatOutlivesItsLimit(t *testing.T) {
	server, url := Start(t)
	release := holdConsumerSaves(t, server, Connect(t, url), 1)
	stop := startStop(server, server.detach(), (*natsserver.Server).Shutdown)
	testwait.Receive(t, "nats-server to say that it has shut down", stop.shut)
	if stop.endedBy(time.Now(), true) {
		t.Fatal("the stop ended while the server still saved a consumer's state")
	}
	if late := stop.late(); !strings.Contains(late, "still saved a consumer's state") || !strings.Contains(late, server.StoreDir()) {
		t.Fatalf("a stop whose limit passed while the server saved a consumer's state says %q, want that save and its store", late)
	}
	release()
	if end, bounded := testwait.GiveUpAt(t); !stop.endedBy(end, bounded) {
		t.Fatal(stop.late())
	}
}
