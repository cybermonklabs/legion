//go:build natslive

package softlimit_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
)

// mailboxStream and notificationStream are the names of ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS,
// the streams whose writers the tests make.
const (
	mailboxStream      = "ENVOY_MAILBOXES"
	notificationStream = "ENVOY_NOTIFICATIONS"
)

// tableSettings are the bounds of the "Ordinary admission" table: S 1,000,000 B, τ 2 s and B_w
// 64 KiB.
var tableSettings = softlimit.Settings{SoftLimit: 1_000_000, ReadingAge: 2 * time.Second, WriterBytes: 64 << 10}

// leader is a stream's leader as a logic row's writer reads it, in the row's synctest bubble: each
// read answers the bytes the row set, delay after its request was sent.
type leader struct {
	mu    sync.Mutex
	bytes uint64
	delay time.Duration
}

func (l *leader) set(bytes uint64, delay time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bytes, l.delay = bytes, delay
}

func (l *leader) read(context.Context) (uint64, error) {
	l.mu.Lock()
	bytes, delay := l.bytes, l.delay
	l.mu.Unlock()
	time.Sleep(delay)
	return bytes, nil
}

// read has w read its stream's bytes, which must succeed.
func read(t *testing.T, w *softlimit.Writer) {
	t.Helper()
	if err := w.Read(t.Context()); err != nil {
		t.Fatalf("read: %v", err)
	}
}

// admit has w admit an ordinary write of size under id, which it must admit.
func admit(t *testing.T, w *softlimit.Writer, id string, size uint64) *softlimit.Write {
	t.Helper()
	write, err := w.Admit(softlimit.Ordinary, id, size)
	if err != nil {
		t.Fatalf("admit the write %q of %d bytes: %v", id, size, err)
	}
	return write
}

// refuse has w admit an ordinary write of size under id, which it must refuse for cause, and
// returns the refusal.
func refuse(t *testing.T, w *softlimit.Writer, id string, size uint64, cause error) *softlimit.Refusal {
	t.Helper()
	write, err := w.Admit(softlimit.Ordinary, id, size)
	var refusal *softlimit.Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, softlimit.ErrRefused) || !errors.Is(err, cause) {
		t.Fatalf("the write %q of %d bytes: %+v, %v; want it refused: %v", id, size, write, err, cause)
	}
	return refusal
}

// requireUnreflected fails the test unless w's unreflected bytes are want.
func requireUnreflected(t *testing.T, w *softlimit.Writer, what string, want uint64) {
	t.Helper()
	if got := w.Unreflected(); got != want {
		t.Fatalf("%s: %d bytes are unreflected, want %d", what, got, want)
	}
}

// overheadWrite is a message whose data is 1,000 bytes and whose stored size, NATS's stored-byte
// overhead and its header included, is 2,000.
func overheadWrite(t *testing.T) (string, natsgo.Header, []byte) {
	t.Helper()
	subject, key := sessionMailbox("ses_overhead", ctxN(1)), "Envoy-Pad"
	data := make([]byte, 1000)
	// The record's 34 bytes beside its subject, header and data; the header's NATS/1.0, CRLF and
	// closing CRLF; the pad's key, colon, space and CRLF.
	pad := 2000 - 34 - len(subject) - len("NATS/1.0\r\n\r\n") - len(key) - len(": \r\n") - len(data)
	header := natsgo.Header{key: {strings.Repeat("p", pad)}}
	if got := softlimit.StoredSize(subject, header, data); got != 2000 {
		t.Fatalf("the write's stored size is %d, want 2,000", got)
	}
	return subject, header, data
}

// fanoutRows runs, as subtests of t, the rows of the "Ordinary admission" table that go through
// fan-out: its sender-notice and agent-input rows. fanout_live_test.go sets it, so this file names
// nothing of fan-out and builds beside the admitter alone, where those rows do not run.
var fanoutRows func(t *testing.T)

// Every row of the "Ordinary admission" table. The rows of the writer's own rule run in a synctest
// bubble against a stand-in leader whose answers the row sets: a reading's age runs on the
// bubble's monotonic clock from the instant its request was sent. The sender-notice and
// agent-input rows run on a three-server cluster with ENVOY_MAILBOXES past every partition owner's
// soft limit, each row in a partition of its own, through a driver of the protocol core and the
// copy writer that keeps a refused source unsettled; the last row takes the filler away, so
// capacity returns for every row's waiting source. Those rows are fan-out's, run through
// fanoutRows.
func TestOrdinaryAdmissionDecidesEachCase(t *testing.T) {
	logic := func(name string, row func(t *testing.T, l *leader, w *softlimit.Writer)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &leader{}
				w, err := softlimit.New(mailboxStream, tableSettings, l.read)
				if err != nil {
					t.Fatalf("softlimit.New: %v", err)
				}
				row(t, l, w)
			})
		})
	}

	logic("no reading yet: a write of 1 KiB is refused", func(t *testing.T, _ *leader, w *softlimit.Writer) {
		refuse(t, w, "write", 1<<10, softlimit.ErrNoReading)
	})

	logic("900,000 B sent 1.5 s ago: a write of 1 KiB is admitted", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(1500 * time.Millisecond)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent 2.1 s ago: a write of 1 KiB is refused, older than τ measured from the send", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 1500*time.Millisecond)
		read(t, w)
		// The answer came 1.5 s after the send: 0.6 s after it, the reading is 2.1 s old.
		time.Sleep(600 * time.Millisecond)
		if r := refuse(t, w, "write", 1<<10, softlimit.ErrStaleReading); r.Age < 2100*time.Millisecond {
			t.Fatalf("the refusal weighs a reading %s old, want its age from the send, at least 2.1 s", r.Age)
		}
	})

	logic("900,000 B sent 1.99 s ago by the monotonic clock: a write of 1 KiB is admitted", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(1990 * time.Millisecond)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent exactly τ ago: a write of 1 KiB is admitted, the reading still valid", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(tableSettings.ReadingAge)
		admit(t, w, "write", 1<<10)
	})

	logic("900,000 B sent just past τ ago: a write of 1 KiB is refused, older than τ", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		time.Sleep(tableSettings.ReadingAge + time.Nanosecond)
		if r := refuse(t, w, "write", 1<<10, softlimit.ErrStaleReading); r.Age != tableSettings.ReadingAge+time.Nanosecond {
			t.Fatalf("the refusal weighs a reading %s old, want %s", r.Age, tableSettings.ReadingAge+time.Nanosecond)
		}
	})

	logic("990,000 B with 9,000 B unreflected: a write of 2,000 B with overhead is refused, over S", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		admit(t, w, "earlier", 9_000)
		l.set(990_000, 0)
		read(t, w)
		subject, header, data := overheadWrite(t)
		r := refuse(t, w, "write", softlimit.StoredSize(subject, header, data), softlimit.ErrSoftLimit)
		if r.Reading != 990_000 || r.Unreflected != 9_000 || r.Size != 2_000 {
			t.Fatalf("the refusal weighs a reading of %d, %d unreflected and a write of %d, want 990,000, 9,000 and 2,000", r.Reading, r.Unreflected, r.Size)
		}
		// The write's data alone fits: its overhead is what carries it past S.
		admit(t, w, "data alone", uint64(len(data)))
	})

	logic("950,000 B with 64 KiB unreflected: a write of 1 KiB is refused, B_w reached", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		admit(t, w, "earlier", 64<<10)
		l.set(950_000, 0)
		read(t, w)
		refuse(t, w, "write", 1<<10, softlimit.ErrWriterBytes)
	})

	logic("a reading that started before a write's acknowledgement: the write is still unreflected", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		write := admit(t, w, "write", 1<<10)
		l.set(900_000+1<<10, time.Second)
		done := make(chan error, 1)
		go func() { done <- w.Read(t.Context()) }()
		time.Sleep(500 * time.Millisecond)
		write.Stored()
		if err := <-done; err != nil {
			t.Fatalf("read: %v", err)
		}
		requireUnreflected(t, w, "after a reading sent half a second before the write's acknowledgement", 1<<10)
	})

	logic("a reading that started after a write's acknowledgement: the write is no longer unreflected", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		write := admit(t, w, "write", 1<<10)
		write.Stored()
		time.Sleep(time.Millisecond)
		l.set(900_000+1<<10, 0)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the write's acknowledgement", 0)
	})

	logic("an uncertain publication: counted until a retry or a verified duplicate answer", func(t *testing.T, l *leader, w *softlimit.Writer) {
		l.set(900_000, 0)
		read(t, w)
		uncertain := admit(t, w, "uncertain", 1<<10)
		for range 2 {
			time.Sleep(time.Second)
			read(t, w)
		}
		requireUnreflected(t, w, "after readings sent after a publication that had no answer", 1<<10)
		retry := admit(t, w, "uncertain", 1<<10)
		requireUnreflected(t, w, "once its retry is admitted under the same id", 1<<10)
		retry.Stored()
		uncertain.Stored()
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the retry's acknowledgement", 0)

		verified := admit(t, w, "verified", 1<<10)
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after a second publication that had no answer", 1<<10)
		// A read-back finds the message, as a duplicate answer verified as the write's own does.
		verified.Stored()
		requireUnreflected(t, w, "at the verified answer", 1<<10)
		time.Sleep(time.Second)
		read(t, w)
		requireUnreflected(t, w, "after a reading sent after the verified answer", 0)
	})

	if fanoutRows != nil {
		fanoutRows(t)
	}
}

// ctxN is the n-th context id: 64 lowercase hexadecimal characters, the form native.ContextID
// writes.
func ctxN(n int) string {
	return fmt.Sprintf("%064x", n)
}

// sessionMailbox is session sid's mailbox in context ctx, as ENVOY_MAILBOXES names it:
// notifications.envoy.mailbox.session.<sid>.<ctx>.
func sessionMailbox(sid, ctx string) string {
	return "notifications.envoy.mailbox.session." + sid + "." + ctx
}

// body is a source body of size bytes.
func body(size int) []byte {
	return []byte(`{"test":"` + strings.Repeat("s", max(size-11, 0)) + `"}`)
}

func jetStream(t *testing.T, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// leaderBytes is stream's stored bytes, as its leader answers js's information request of the
// stream.
func leaderBytes(t *testing.T, js jetstream.JetStream, stream string) uint64 {
	t.Helper()
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s's bytes: %v", stream, err)
	}
	return s.CachedInfo().State.Bytes
}

// startStreams starts a three-server cluster that holds ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS,
// each of three file copies, as deployed: StoredSize is the size of a file store's record. Each
// takes the subjects of its stream that the tests store on, and ENVOY_MAILBOXES takes per-message
// TTLs, as fan-out's copies carry. It returns a JetStream client of the cluster.
func startStreams(t *testing.T) jetstream.JetStream {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, config := range []natsgo.StreamConfig{
		{Name: mailboxStream, Subjects: []string{"notifications.envoy.mailbox.>"}, Storage: natsgo.FileStorage, Replicas: 3, AllowMsgTTL: true},
		{Name: notificationStream, Subjects: []string{"notifications.agent.>"}, Storage: natsgo.FileStorage, Replicas: 3},
	} {
		cluster.CreateStream(t, config)
		testnats.AwaitStreamCopies(t, legacy, config.Name, config.Replicas)
	}
	return jetStream(t, conn)
}

// A write is admitted by the bytes the stream stores for it: for a message with no header, one
// with a header of several values, and one of ENVOY_NOTIFICATIONS, StoredSize is the rise of the
// stream's stored bytes that its store makes, as the stream's leader answers them.
func TestAWriteIsAdmittedByTheBytesTheStreamStoresForIt(t *testing.T) {
	js := startStreams(t)
	for _, c := range []struct {
		name, stream, subject string
		header                natsgo.Header
		data                  []byte
	}{
		{"a message with no header", mailboxStream, sessionMailbox("ses_size", ctxN(1)), nil, body(1000)},
		{"a message with a header of several values", mailboxStream, sessionMailbox("ses_size", ctxN(2)),
			natsgo.Header{"Envoy-Test": {"a"}, jetstream.MsgTTLHeader: {"72h"}, "Envoy-Two": {"x", "yy"}}, body(300)},
		{"a message of ENVOY_NOTIFICATIONS", notificationStream, "notifications.agent.INFRA.ses_size", natsgo.Header{"Envoy-Test": {"b"}}, body(10)},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := leaderBytes(t, js, c.stream)
			ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: c.subject, Header: c.header, Data: c.data})
			if err != nil || ack.Stream != c.stream || ack.Duplicate {
				t.Fatalf("store the message: %+v, %v; want it stored in %s", ack, err, c.stream)
			}
			if rise, want := leaderBytes(t, js, c.stream)-before, softlimit.StoredSize(c.subject, c.header, c.data); rise != want {
				t.Fatalf("the store raised %s's bytes by %d, want StoredSize's %d", c.stream, rise, want)
			}
		})
	}
}
