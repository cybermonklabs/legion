package jsstore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox/jsstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
		asker := connect(t, cluster.URL())
		other := stream + "_OTHER"
		cluster.CreateStream(t, nats.StreamConfig{Name: other, Subjects: []string{"other." + prefix + ">"}, Replicas: 1, AllowDirect: true})
		rig.Aim = func(t *testing.T, subject, answer string) {
			ask, request := "$JS.API.DIRECT.GET."+other, `{"last_by_subj":"other.`+subject+`"}`
			block := "NATS/1.0\r\nEnvoy-Role-Copy: record\r\n\r\n"
			switch answer {
			case rolemailboxtest.NoCopy:
				ask, request = "$JS.API.STREAM.INFO."+stream, ""
			case rolemailboxtest.HiddenHeaders:
				block += "After: the empty line\r\n\r\n"
			case rolemailboxtest.NoHeader:
				request = strings.Replace(request, "}", `,"no_hdr":true}`, 1)
			}
			last := streamState(t, cluster.JetStream(t), other).LastSeq
			cluster.AwaitInterest(t, "other."+subject)
			testnats.PublishHeaderBlock(t, cluster.Servers[0].URL(), "", "other."+subject, []byte(block), []byte("planted"))
			testwait.Until(t, "the message to be stored that the answer copies", func() (uint64, bool) {
				now := streamState(t, cluster.JetStream(t), other).LastSeq
				return now, now > last
			})
			if err := asker.PublishRequest(ask, subject, []byte(request)); err != nil {
				t.Fatal(err)
			}
		}
		rig.Pull = func(t *testing.T) string {
			subject, js := "other."+prefix+"pulled", cluster.JetStream(t)
			if _, err := js.AddConsumer(other, &nats.ConsumerConfig{Durable: "pull", AckPolicy: nats.AckNonePolicy}); err != nil {
				t.Fatal(err)
			}
			next := "$JS.API.CONSUMER.MSG.NEXT." + other + ".pull"
			testwait.Until(t, "the asker's server to know the consumer", func() (error, bool) {
				_, err := asker.Request(next, []byte(`{"batch":1,"no_wait":true}`), time.Second)
				return err, err == nil
			})
			if _, err := js.Publish(subject, []byte("pulled")); err != nil {
				t.Fatal(err)
			}
			if err := asker.PublishRequest(next, prefix+"a.b.pulled", []byte("1")); err != nil {
				t.Fatal(err)
			}
			return subject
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
		rig.StandStill = func(t *testing.T) func() {
			var thaws []func()
			for _, server := range cluster.Servers {
				thaws = append(thaws, server.Freeze(t))
			}
			return func() {
				for _, thaw := range thaws {
					thaw()
				}
			}
		}
		return rig
	})
}

func streamConfig(name, prefix string, replicas int) nats.StreamConfig {
	return nats.StreamConfig{
		Name: name, Subjects: []string{prefix + ">"}, Replicas: replicas, Storage: nats.FileStorage,
		MaxBytes: rolemailboxtest.Room, Discard: nats.DiscardNew, AllowDirect: true, MaxMsgsPerSubject: 1, DiscardNewPerSubject: true,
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
	if err := through.Put(t.Context(), subject, nil, []byte("x")); !errors.Is(err, rolemailbox.ErrTryAgain) || time.Since(began) > limit+busyMachine {
		t.Fatalf("a put whose answer was lost: %v after %s", err, time.Since(began))
	}
	withheld.Release()
	if err := through.Put(t.Context(), subject, nil, []byte("x")); !errors.Is(err, rolemailbox.ErrThere) {
		t.Fatalf("the same put again: %v", err)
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
	group.Wait()
	if got, err := store.Read(t.Context(), subject); err != nil || string(got.Body) != "x" {
		t.Errorf("the copy after an end that never arrived: %+v, %v", got, err)
	}
}

func TestTheAnswerAboutAnotherStreamOrCopyIsNoAnswer(t *testing.T) {
	t.Parallel()
	const stream, other, prefix = "MAILBOXES", "OTHERS", "notifications.envoy.mailbox.crossed."
	const box, anotherBox = prefix + "a.b", prefix + "c.d"
	const subject, another = box + ".1", anotherBox + ".1"
	_, url := testnats.Start(t)
	direct := connect(t, url)
	testnats.CreateStreamOn(t, direct, streamConfig(stream, prefix, 1))
	testnats.CreateStreamOn(t, direct, streamConfig(other, "others.", 1))
	for _, of := range []string{subject, another} {
		if err := jsstore.New(direct, stream).Put(t.Context(), of, nil, []byte(of)); err != nil {
			t.Fatalf("put %s: %v", of, err)
		}
	}
	info := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+stream)
	info.Misdirect(0, math.MaxInt, "$JS.API.STREAM.INFO."+other)
	ofAnother := func(request []byte) ([]byte, error) {
		return bytes.Replace(request, []byte(box), []byte(anotherBox), 1), nil
	}
	get := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+stream, ofAnother)
	list := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+stream, ofAnother)
	identity, err := jsstore.New(connect(t, info.URL()), stream).Identity(t.Context())
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the identity of %s, answered with %s, is %q, %v", stream, other, identity, err)
	}
	got, err := jsstore.New(connect(t, get.URL()), stream).Read(t.Context(), subject)
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the read of %s, answered with %s, is %+v, %v", subject, another, got, err)
	}
	listed, err := jsstore.New(connect(t, list.URL()), stream).Subjects(t.Context(), box)
	if !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrOtherAnswer) {
		t.Errorf("the copies of %s, answered with those of %s, are %q, %v", box, anotherBox, listed, err)
	}
	const literal = box + ".>"
	if _, err := jetStream(t, direct).Publish(literal, nil); err != nil {
		t.Fatalf("publish on %s: %v", literal, err)
	}
	if listed, err := jsstore.New(direct, stream).Subjects(t.Context(), box); err != nil || !slices.Equal(listed, []string{subject, literal}) {
		t.Errorf("the copies of %s, with a message on %s, are %q, %v", box, literal, listed, err)
	}
}

// Such a member has no Raft node yet, names itself as the leader and holds nothing.
func TestAMemberThatIsStillStartingDoesNotEmptyAMailbox(t *testing.T) {
	t.Parallel()
	const stream, box = "STARTING", "starting.ACME.reviewer"
	_, url := testnats.Start(t)
	testnats.CreateStreamOn(t, connect(t, url), streamConfig(stream, "starting.", 1))
	member := testnats.StartStartingMember(t, url, stream)
	store := jsstore.New(connect(t, member.URL()), stream)
	if err := store.Put(testwait.Context(t), box+".1", nil, []byte("mail")); err != nil {
		t.Fatal(err)
	}
	member.Answers(func(bool) bool { return true })
	for call, answered := range map[string]func(ctx context.Context) (any, error){
		"list the mailbox":       func(ctx context.Context) (any, error) { return store.Subjects(ctx, box) },
		"list the stream":        func(ctx context.Context) (any, error) { return store.Subjects(ctx, "") },
		"read what no get found": func(ctx context.Context) (any, error) { return store.Read(ctx, box+".2") },
		"read the identity":      func(ctx context.Context) (any, error) { return store.Identity(ctx) },
	} {
		if got, err := answered(testwait.Context(t)); !errors.Is(err, rolemailbox.ErrTryAgain) || !errors.Is(err, bus.ErrNotFromLeader) {
			t.Errorf("%s: %v, %v; the leader did not answer", call, got, err)
		}
	}
	if stored, err := store.Read(testwait.Context(t), box+".1"); err != nil || string(stored.Body) != "mail" {
		t.Errorf("read the copy that waits: %+v, %v", stored, err)
	}
	member.Answers(nil)
	if got, err := store.Subjects(testwait.Context(t), box); err != nil || len(got) != 1 {
		t.Errorf("the leader's list after it: %v, %v", got, err)
	}
}

// Such a member had a write error, and answers until its server is restarted.
func TestTheMailWorksBesideAMemberThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	const stream, subject = "LEADERLESS", "leaderless.ACME.reviewer.1"
	_, url := testnats.Start(t)
	testnats.CreateStreamOn(t, connect(t, url), streamConfig(stream, "leaderless.", 1))
	store := jsstore.New(connect(t, testnats.StartLeaderlessMember(t, url, stream).URL()), stream)
	if err := store.Put(testwait.Context(t), subject, nil, []byte("mail")); err != nil {
		t.Fatalf("store the mail: %v", err)
	}
	stored, err := store.Read(testwait.Context(t), subject)
	if err != nil || string(stored.Body) != "mail" {
		t.Errorf("read the mail: %+v, %v", stored, err)
	}
	if got, err := store.Subjects(testwait.Context(t), ""); err != nil || !slices.Equal(got, []string{subject}) {
		t.Errorf("list the mail: %v, %v", got, err)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachRefusedRequestOfTheMailboxWritesItsLine(t *testing.T) {
	const absent, small, subject = "ABSENT", "SMALL", "small.ACME.reviewer.1"
	_, url := testnats.Start(t)
	conn := connect(t, url)
	config := streamConfig(small, "small.", 1)
	config.MaxMsgSize = 100
	testnats.CreateStreamOn(t, conn, config)
	const gone, noMessage = 10059, 10037
	for _, row := range []struct {
		name, stream string
		request      func(ctx context.Context, store *jsstore.Store) error
		want         []eventlinetest.APIError
	}{
		{"a list", absent, func(ctx context.Context, store *jsstore.Store) error {
			_, err := store.Subjects(ctx, "small.ACME.reviewer")
			return err
		},
			[]eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "Store.send", Code: gone}}},
		{"a read", absent, func(ctx context.Context, store *jsstore.Store) error { _, err := store.Read(ctx, subject); return err },
			[]eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "Store.send", Code: gone}}},
		{"an end", absent, func(ctx context.Context, store *jsstore.Store) error { return store.End(ctx, subject, 1) },
			[]eventlinetest.APIError{{Family: "STREAM.PURGE", Caller: "Store.send", Code: gone}}},
		{"a read of a copy that is gone", small, func(ctx context.Context, store *jsstore.Store) error { _, err := store.Read(ctx, subject); return err },
			[]eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "Store.send", Code: noMessage}}},
		{"control: a write, whose answer is no answer of the API", small, func(ctx context.Context, store *jsstore.Store) error {
			return store.Put(ctx, subject, nil, make([]byte, 200))
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.RoleService, "mailbox-errors", time.Hour)
			if err := row.request(testwait.Context(t), jsstore.New(conn, row.stream)); err == nil {
				t.Fatal("the request was not refused")
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Errorf("the request wrote the lines %+v, want %+v", got, row.want)
			}
		})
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
		if err := store.Put(t.Context(), subject, nil, make([]byte, body)); !errors.Is(err, rolemailbox.ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := map[string]string{"Envoy-Role-Copy": strings.Repeat("x", 70_000)}
	config.MaxMsgSize = -1
	testnats.UpdateStream(t, jetStream(t, conn), config)
	if err := store.Put(t.Context(), subject, long, nil); !errors.Is(err, rolemailbox.ErrTooLarge) {
		t.Errorf("a header above the server's limit: %v", err)
	}
	conn.Close()
	if err := store.Put(t.Context(), subject, nil, nil); !errors.Is(err, rolemailbox.ErrTryAgain) {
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
