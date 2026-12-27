package testnats

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

type reports struct {
	testing.TB
	errors []string
}

func (r *reports) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestAStopNamesAConsumerSaveThatOutlivesItsLimit(t *testing.T) {
	server, url := Start(t)
	release := holdConsumerSaves(t, server, Connect(t, url), 1)
	stop := startStopOn(server, server.detach(), time.Now(), (*natsserver.Server).Shutdown)
	testwait.Receive(t, "nats-server to say that it has shut down", stop.shut)
	if stop.endedBy(time.Now(), true) {
		t.Fatal("the stop ended while the server still saved a consumer's state")
	}
	got := &reports{TB: t}
	reportLate(got, stop, nil, nil, "at its limit")
	if len(got.errors) != 1 || !strings.Contains(got.errors[0], "still saved a consumer's state") || !strings.Contains(got.errors[0], server.StoreDir()) {
		t.Fatalf("a stop whose limit passed while the server saved a consumer's state reported %q, want one report of that save and its store", got.errors)
	}
	release()
	if end, bounded := testwait.GiveUpAt(t); !stop.endedBy(end, bounded) {
		t.Fatal(stop.late())
	}
}
