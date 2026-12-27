package jsstore_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestStoreContract(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	streams := 0
	rolemailboxtest.Run(t, func(t *testing.T) rolemailboxtest.Rig {
		streams++
		stream := fmt.Sprintf("MAILBOXES_%d", streams)
		prefix := fmt.Sprintf("notifications.envoy.mailbox.case%d.", streams)
		cluster.CreateStream(t, streamConfig(stream, prefix, 3))
		testnats.AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
		rig := rolemailboxtest.Rig{Store: jsstore.New(connect(t, cluster.URL()), stream), Prefix: prefix}
		for _, server := range cluster.Servers {
			rig.Others = append(rig.Others, jsstore.New(connect(t, server.URL()), stream))
		}
		rig.Break = func(t *testing.T, unopenable, damaged string) func() {
			const broken = 2
			last := streamState(t, cluster.JetStream(t), stream).LastSeq
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			mend := breakCopies(t, cluster.Servers[broken], stream, unopenable, damaged)
			cluster.AwaitReady(t)
			cluster.AwaitStreamStored(t, "$G", stream, 3, last)
			cluster.MoveStreamLeader(t, stream, broken)
			return mend
		}
		rig.StopLeader = func(t *testing.T) func() {
			info := testnats.AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
			stopped := []int{cluster.Member(info.Cluster.Replicas[0].Name), cluster.Member(info.Cluster.Leader)}
			left := cluster.MemberJetStream(t, cluster.Member(info.Cluster.Replicas[1].Name))
			for _, member := range stopped {
				cluster.Servers[member].Stop(t)
			}
			testwait.Until(t, "the server left alone to answer although nobody leads", func() (string, bool) {
				info, err := left.StreamInfo(stream, nats.MaxWait(200*time.Millisecond))
				if err != nil {
					return err.Error(), false
				}
				return "led by " + info.Cluster.Leader, info.Cluster.Leader == ""
			})
			return func() {
				for _, member := range stopped {
					cluster.Servers[member].Start(t)
				}
				cluster.AwaitReady(t)
			}
		}
		rig.StandStill = func(t *testing.T) func() { return standStill(t, cluster.Servers...) }
		return rig
	})
}

func TestStoreContractOnOneServer(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	streams := 0
	rolemailboxtest.Run(t, func(t *testing.T) rolemailboxtest.Rig {
		streams++
		stream := fmt.Sprintf("MAILBOXES_%d", streams)
		prefix := fmt.Sprintf("notifications.envoy.mailbox.case%d.", streams)
		conn := connect(t, url)
		testnats.CreateStreamOn(t, conn, streamConfig(stream, prefix, 1))
		store := jsstore.New(conn, stream)
		return rolemailboxtest.Rig{
			Store: store, Prefix: prefix, Others: []rolemailbox.Store{store},
			Break: func(t *testing.T, unopenable, damaged string) func() {
				mend := breakCopies(t, server, stream, unopenable, damaged)
				testwait.Until(t, "the store to answer after the restart", func() (error, bool) {
					_, err := store.Identity(t.Context())
					return err, err == nil
				})
				return mend
			},
			StandStill: func(t *testing.T) func() { return standStill(t, server) },
		}
	})
}

func standStill(t *testing.T, servers ...*testnats.Server) (goOn func()) {
	t.Helper()
	var thaws []func()
	for _, server := range servers {
		thaws = append(thaws, server.Freeze(t))
	}
	return func() {
		for _, thaw := range thaws {
			thaw()
		}
	}
}

func streamConfig(name, prefix string, replicas int) nats.StreamConfig {
	return nats.StreamConfig{
		Name: name, Subjects: []string{prefix + ">"}, Replicas: replicas, Storage: nats.FileStorage,
		MaxBytes: rolemailboxtest.Room, Discard: nats.DiscardNew, AllowDirect: true,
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

func streamState(t *testing.T, js nats.JetStreamContext, stream string) nats.StreamState {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State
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

	const second, limit, busyMachine = time.Second, 5 * time.Second, 500 * time.Millisecond
	withheld := proxy.WithholdPublishAck(stream, 1)
	began := time.Now()
	if stored, err := through.Put(t.Context(), subject, nil, []byte("x")); !errors.Is(err, rolemailbox.ErrTryAgain) || time.Since(began) > limit+busyMachine {
		t.Fatalf("a put whose answer was lost: %+v, %v after %s", stored, err, time.Since(began))
	}
	withheld.Release()
	if stored, err := through.Put(t.Context(), subject, nil, []byte("x")); err != nil || !stored.Found || stored.Sequence != 1 {
		t.Fatalf("the same put again: %+v, %v", stored, err)
	}
	if last := streamState(t, jetStream(t, direct), stream).LastSeq; last != 1 {
		t.Fatalf("the stream ends at %d: the put was sent more than once", last)
	}

	read := func(s *jsstore.Store) error { _, err := s.Read(t.Context(), subject); return err }
	list := func(s *jsstore.Store) error { _, err := s.Subjects(t.Context(), ""); return err }
	end := func(s *jsstore.Store) error { return s.End(t.Context(), subject, 1) }
	var group sync.WaitGroup
	for _, row := range []struct {
		name, api  string
		call       func(*jsstore.Store) error
		lost, sent int
		within     time.Duration
		want       error
	}{
		{"a read whose first answer is lost", "STREAM.MSG.GET.", read, 1, 2, second, nil},
		{"a read without an answer", "STREAM.MSG.GET.", read, 100, 5, limit, rolemailbox.ErrTryAgain},
		{"a list of the whole stream without an answer", "STREAM.INFO.", list, 100, 5, limit, rolemailbox.ErrTryAgain},
		{"an end whose answer is lost", "STREAM.PURGE.", end, 1, 1, limit, rolemailbox.ErrTryAgain},
	} {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API."+row.api+stream)
		lossy := jsstore.New(connect(t, relay.URL()), stream)
		relay.Arm(row.lost)
		group.Go(func() {
			began := time.Now()
			err := row.call(lossy)
			if took := time.Since(began); !errors.Is(err, row.want) || relay.Sent() != row.sent || took > row.within+busyMachine {
				t.Errorf("%s: %v after %d requests and %s, want %v after %d and %s", row.name, err, relay.Sent(), took, row.want, row.sent, row.within)
			}
		})
	}
	withheld = proxy.WithholdPublishAck(stream, 2)
	group.Go(func() {
		if stored, err := through.Put(t.Context(), prefix+"a.b.2", nil, []byte("x")); err != nil || stored.Found || stored.Sequence != 2 {
			t.Errorf("a put whose answer is three seconds late: %+v, %v", stored, err)
		}
	})
	<-withheld.Held()
	held := time.Now()
	testwait.Until(t, "the answer to be three seconds late", func() (time.Duration, bool) {
		late := time.Since(held)
		return late, late >= 3*time.Second
	})
	withheld.Release()
	group.Wait()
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
	if _, err := store.Identity(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a stream that is not there: %v", err)
	}
	config := streamConfig(stream, prefix, 1)
	config.MaxBytes, config.MaxMsgSize, config.Metadata = -1, 1000, nil
	testnats.CreateStreamOn(t, conn, config)
	if identity, err := store.Identity(t.Context()); !errors.Is(err, rolemailbox.ErrTryAgain) {
		t.Errorf("a stream without an identity calls itself %q, %v", identity, err)
	}
	for name, body := range map[string]int{"the stream's limit": 2_000, "the server's limit": int(conn.MaxPayload()) + 1} {
		if _, err := store.Put(t.Context(), subject, nil, make([]byte, body)); !errors.Is(err, rolemailbox.ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := map[string]string{"Envoy-Projects": strings.Repeat("x", 70_000)}
	config.MaxMsgSize = -1
	testnats.UpdateStream(t, jetStream(t, conn), config)
	if _, err := store.Put(t.Context(), subject, long, nil); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("a header above the server's limit: %v", err)
	}
	if _, err := jetStream(t, conn).PublishMsg(&nats.Msg{Subject: subject, Header: nats.Header{rolemailbox.FirstHeader: {"yesterday"}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Read(t.Context(), subject); !errors.Is(err, rolemailbox.ErrUnreadable) {
		t.Errorf("a copy of another form: %+v, %v", got, err)
	}
	conn.Close()
	if _, err := store.Put(t.Context(), subject, nil, nil); !errors.Is(err, rolemailbox.ErrTryAgain) {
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
