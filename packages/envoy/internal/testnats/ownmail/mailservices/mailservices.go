// Package mailservices starts fan-out and the read service for a live test, each as its own login of a real or stood-in
// auth service.
package mailservices

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/ownmail"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Settings are the message servers, a connection that may do everything on them, and the file with the token of each
// service's account. BeforeReading, if set, runs once fan-out is ready and before the read service starts.
type Settings struct {
	Servers                []string
	Admin                  *nats.Conn
	FanOutToken, ReadToken string
	BeforeReading          func()
}

// Start makes the stores and starts both services on them, until the test ends, and the read service until stopReading is
// called. Of the projects, private alone is private.
func Start(t testing.TB, s Settings, private string) (stopReading func()) {
	t.Helper()
	js, err := s.Admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	ownmail.CreateStores(t, s.Admin, private)
	for _, reader := range topology.FanoutReaders() {
		if _, err := js.AddConsumer(reader.Stream, &reader.Consumer.Config, nats.Context(testnats.Context(t))); err != nil {
			t.Fatalf("make the reader %s of %s: %v", reader.Consumer.Config.Durable, reader.Stream, err)
		}
	}
	oldMail := topology.CatchupOldMail().Config
	if _, err := js.AddConsumer(native.MailboxStream, &oldMail, nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make the reader of old mail: %v", err)
	}

	values := service.Values{LogURLs: s.Servers, TokenFile: s.FanOutToken, QuietCopies: 1}
	fanout := service.New(values, slog.New(slog.NewJSONHandler(logged(t, "fan-out"), nil)), clock.Real(), service.Copying(values))
	ownmail.Run(t, "fan-out", fanout.Run, fanout.Handler())
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, fmt.Sprintf("the first place of slice %d", slice), func() bool {
			_, err := js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
			return err == nil
		})
	}

	ownmail.CompareLists(t, s.Admin)
	if s.BeforeReading != nil {
		s.BeforeReading()
	}
	return Read(t, s.Servers, s.ReadToken, clock.Real())
}

// Read starts the read service with the clock c, on the stores that Start made, until stop is called or the test ends.
// It returns once the service reads old mail, which one that follows another does after 10 seconds: a session that asks
// before gets a wait of up to 30.
func Read(t testing.TB, servers []string, tokenFile string, c clock.Clock) (stop func()) {
	t.Helper()
	log := logged(t, "the read service")
	reads := catchup.New(catchup.Values{NATSURLs: servers, TokenFile: tokenFile, OldMailBytes: 1 << 30}, slog.New(slog.NewJSONHandler(log, nil)), c)
	stop = ownmail.Run(t, "the read service", reads.Run, reads.Handler())
	logtest.AwaitLogged(t, log, "the read service to read old mail", `"duty":"backlog"`)
	return stop
}

func logged(t testing.TB, who string) *logtest.Buffer {
	log := &logtest.Buffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s logged:\n%s", who, log)
		}
	})
	return log
}
