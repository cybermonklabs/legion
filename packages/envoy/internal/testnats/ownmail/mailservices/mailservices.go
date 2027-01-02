// Package mailservices starts fan-out and the read service for a live test, each as its own login of a real or stood-in
// auth service.
package mailservices

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/ownmail"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Settings are the message servers, a connection that may do everything on them, and the file with the token of each
// service's account.
type Settings struct {
	Servers                []string
	Admin                  *nats.Conn
	FanOutToken, ReadToken string
}

// Start makes the stores and starts both services on them, until the test ends. Of the projects, private alone is private.
func Start(t testing.TB, s Settings, private string) {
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
	fanout := service.New(values, logs(t, "fan-out"), clock.Real(), service.Copying(values))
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

	comparesTheLists(t, s.Admin, js)
	reads := catchup.New(catchup.Values{NATSURLs: s.Servers, TokenFile: s.ReadToken, OldMailBytes: 1 << 30}, logs(t, "the read service"), clock.Real())
	ownmail.Run(t, "the read service", reads.Run, reads.Handler())
}

func logs(t testing.TB, who string) *slog.Logger {
	log := &logtest.Buffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s logged:\n%s", who, log)
		}
	})
	return slog.New(slog.NewJSONHandler(log, nil))
}

func comparesTheLists(t testing.TB, admin *nats.Conn, js nats.JetStreamContext) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	loss, err := native.DecodeFanoutLoss(kept.Data)
	if err != nil {
		t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: loss.StreamID + "." + loss.Value, RecordsID: ownmail.StreamID("KV_" + topology.SessionRecordsBucket)})
	if err != nil {
		t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		t.Fatal(err)
	}
	ownmail.Put(t, admin, topology.SessionRecordsBucket, "duty.lists", duty)
}
