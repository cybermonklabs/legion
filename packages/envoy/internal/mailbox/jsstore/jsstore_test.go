package jsstore_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mailbox"
	"github.com/sjawhar/envoy/internal/mailbox/jsstore"
	"github.com/sjawhar/envoy/internal/mailbox/mailboxtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestStoreContract(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	streams := 0
	mailboxtest.Run(t, func(t *testing.T) mailboxtest.Rig {
		streams++
		stream := fmt.Sprintf("MAILBOXES_%d", streams)
		prefix := fmt.Sprintf("notifications.envoy.mailbox.case%d.", streams)
		cluster.CreateStream(t, streamConfig(stream, prefix, 3))
		testnats.AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
		rig := mailboxtest.Rig{Store: jsstore.New(connect(t, cluster.URL()), stream), Prefix: prefix}
		for _, server := range cluster.Servers {
			rig.Others = append(rig.Others, jsstore.New(connect(t, server.URL()), stream))
		}
		rig.Break = func(t *testing.T, unopenable, damaged string) func() {
			const broken = 2
			last := lastSequence(t, cluster.JetStream(t), stream)
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			mend := breakCopies(t, cluster.Servers[broken], stream, unopenable, damaged)
			cluster.AwaitReady(t)
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			cluster.MoveStreamLeader(t, stream, broken)
			return mend
		}
		rig.Split = func(t *testing.T) mailboxtest.Split { return startSplit(t, stream, prefix) }
		rig.StopLeader = func(t *testing.T) func() {
			info := testnats.AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
			stopped := []int{cluster.Member(info.Cluster.Leader), cluster.Member(info.Cluster.Replicas[0].Name)}
			left := cluster.MemberJetStream(t, cluster.Member(info.Cluster.Replicas[1].Name))
			for _, member := range stopped {
				cluster.Servers[member].Stop(t)
			}
			testwait.Until(t, "the server left alone to lead no longer, if the first stop made it the leader", func() (string, bool) {
				info, err := left.StreamInfo(stream, nats.MaxWait(200*time.Millisecond))
				if err != nil {
					return err.Error(), true
				}
				return info.Cluster.Leader, info.Cluster.Leader == ""
			})
			return func() {
				for _, member := range stopped {
					cluster.Servers[member].Start(t)
				}
				cluster.AwaitReady(t)
			}
		}
		return rig
	})
}

func TestStoreContractOnOneServer(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	streams := 0
	mailboxtest.Run(t, func(t *testing.T) mailboxtest.Rig {
		streams++
		stream := fmt.Sprintf("MAILBOXES_%d", streams)
		prefix := fmt.Sprintf("notifications.envoy.mailbox.case%d.", streams)
		conn := connect(t, url)
		testnats.CreateStreamOn(t, conn, streamConfig(stream, prefix, 1))
		store := jsstore.New(conn, stream)
		return mailboxtest.Rig{
			Store: store, Prefix: prefix, Others: []mailbox.Store{store},
			Break: func(t *testing.T, unopenable, damaged string) func() {
				mend := breakCopies(t, server, stream, unopenable, damaged)
				testwait.Until(t, "the store to answer after the restart", func() (error, bool) {
					_, err := store.Identity(t.Context())
					return err, err == nil
				})
				return mend
			},
		}
	})
}

func streamConfig(name, prefix string, replicas int) nats.StreamConfig {
	return nats.StreamConfig{
		Name: name, Subjects: []string{prefix + ">"}, Replicas: replicas, Storage: nats.FileStorage,
		MaxBytes: mailboxtest.Room, Discard: nats.DiscardNew, AllowDirect: true,
		Metadata: map[string]string{bus.StreamIDMetadataKey: name + "-identity"},
	}
}

func connect(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn := testnats.Connect(t, url, func(o *nats.Options) error {
		o.AllowReconnect, o.MaxReconnect, o.ReconnectWait = true, -1, 50*time.Millisecond
		return nil
	})
	t.Cleanup(conn.Close)
	return conn
}

func lastSequence(t *testing.T, js nats.JetStreamContext, stream string) uint64 {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func breakCopies(t *testing.T, server *testnats.Server, stream, unopenable, damaged string) (mend func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens a file without permissions")
	}
	server.Stop(t)
	blocks, err := filepath.Glob(filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(blocks)
	holding := func(subject string) (string, []byte, int) {
		for _, block := range blocks {
			data, err := os.ReadFile(block)
			if err != nil {
				t.Fatal(err)
			}
			if at := bytes.Index(data, []byte(subject)); at >= 0 {
				return block, data, at + len(subject)
			}
		}
		t.Fatalf("no block of %s holds %s", stream, subject)
		return "", nil, 0
	}
	closed, _, _ := holding(unopenable)
	bad, data, body := holding(damaged)
	if bad == closed || bad == blocks[len(blocks)-1] {
		t.Fatalf("%s holds %s and %s holds %s, of %q", closed, unopenable, bad, damaged, blocks)
	}
	data[body+5] ^= 0xff
	if err := errors.Join(os.WriteFile(bad, data, 0o640), os.Chmod(closed, 0)); err != nil {
		t.Fatal(err)
	}
	open := func() {
		if err := os.Chmod(closed, 0o640); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(open)
	server.Start(t)
	return open
}

func TestALostAnswerIsNeverARefusal(t *testing.T) {
	t.Parallel()
	const stream, prefix = "MAILBOXES", "notifications.envoy.mailbox.lost."
	const subject = prefix + "a.b.1"
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(stream, prefix, 1))
	store := jsstore.New(direct, stream)
	proxy := testnats.StartProxy(t, url)
	through := jsstore.New(connect(t, proxy.URL()), stream)

	const second, busyMachine = time.Second, 500 * time.Millisecond
	withheld := proxy.WithholdPublishAck(stream, 1)
	began := time.Now()
	if stored, err := through.Put(t.Context(), subject, nil, []byte("x")); !errors.Is(err, mailbox.ErrTryAgain) || time.Since(began) > second+busyMachine {
		t.Fatalf("a put whose answer was lost: %+v, %v after %s", stored, err, time.Since(began))
	}
	withheld.Release()
	if stored, err := through.Put(t.Context(), subject, nil, []byte("x")); err != nil || !stored.Found || stored.Sequence != 1 {
		t.Fatalf("the same put again: %+v, %v", stored, err)
	}
	if last := lastSequence(t, jetStream(t, direct), stream); last != 1 {
		t.Fatalf("the stream ends at %d: the put was sent more than once", last)
	}

	for _, row := range []struct {
		name, api string
		call      func(*jsstore.Store) error
		again     int
		want      error
	}{
		{"a read is asked again", "STREAM.MSG.GET.", func(s *jsstore.Store) error { _, err := s.Read(t.Context(), subject); return err }, 2, nil},
		{"an end is not", "STREAM.PURGE.", func(s *jsstore.Store) error { return s.End(t.Context(), subject, 1) }, 1, mailbox.ErrTryAgain},
	} {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API."+row.api+stream)
		lossy := jsstore.New(connect(t, relay.URL()), stream)
		relay.Arm(1)
		if err := row.call(lossy); !errors.Is(err, row.want) || relay.Sent() != row.again {
			t.Errorf("%s: %v after %d requests, want %v after %d", row.name, err, relay.Sent(), row.want, row.again)
		}
	}
	if got, err := store.Read(t.Context(), subject); err != nil || string(got.Body) != "x" {
		t.Errorf("the copy after an end that never arrived: %+v, %v", got, err)
	}
}

func TestWhatTheServerRefuses(t *testing.T) {
	t.Parallel()
	const stream, prefix = "MAILBOXES", "notifications.envoy.mailbox.refused."
	const subject = prefix + "a.b.1"
	_, url := testnats.Start(t)
	conn := connect(t, url)
	store := jsstore.New(conn, stream)
	if _, err := store.Identity(t.Context()); !errors.Is(err, mailbox.ErrTryAgain) {
		t.Errorf("a stream that is not there: %v", err)
	}
	config := streamConfig(stream, prefix, 1)
	config.MaxBytes, config.MaxMsgSize, config.Metadata = -1, 1000, nil
	testnats.CreateStreamOn(t, conn, config)
	if identity, err := store.Identity(t.Context()); !errors.Is(err, mailbox.ErrTryAgain) {
		t.Errorf("a stream without an identity calls itself %q, %v", identity, err)
	}
	for name, body := range map[string]int{"the stream's limit": 2_000, "the server's limit": int(conn.MaxPayload()) + 1} {
		if _, err := store.Put(t.Context(), subject, nil, make([]byte, body)); !errors.Is(err, mailbox.ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := map[string]string{"Envoy-Projects": strings.Repeat("x", 70_000)}
	config.MaxMsgSize = -1
	testnats.UpdateStream(t, jetStream(t, conn), config)
	if _, err := store.Put(t.Context(), subject, long, nil); !errors.Is(err, mailbox.ErrTooLarge) {
		t.Errorf("a header above the server's limit: %v", err)
	}
	if _, err := jetStream(t, conn).PublishMsg(&nats.Msg{Subject: subject, Header: nats.Header{mailbox.FirstHeader: {"yesterday"}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(t.Context(), subject); !errors.Is(err, mailbox.ErrUnreadable) {
		t.Errorf("a copy of another form: %+v, %v", got, err)
	}
	conn.Close()
	if _, err := store.Put(t.Context(), subject, nil, nil); !errors.Is(err, mailbox.ErrTryAgain) {
		t.Errorf("a closed connection: %v", err)
	}
}

func jetStream(t *testing.T, conn *nats.Conn) nats.JetStreamContext {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}
