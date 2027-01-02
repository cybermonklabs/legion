//go:build natslive

package copywrite

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func clusterWriter(t testing.TB, edits ...func(*jetstream.StreamConfig)) (jetstream.JetStream, nats.JetStreamContext) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	cfg := jetstream.StreamConfig{Name: "ENVOY_MAILBOXES", Subjects: []string{native.SessionMailboxPrefix + ">"}, Storage: jetstream.FileStorage, Replicas: 3, AllowDirect: true}
	for _, edit := range edits {
		edit(&cfg)
	}
	if _, err = js.CreateStream(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream(nats.MaxWait(3 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return js, legacy
}

func copyFor(session, contextID string, seq uint64) (route.Copy, route.Message) {
	return route.Copy{Session: session, Context: contextID, Kind: "message", ListSeq: 1, Change: 1, MessageID: fmt.Sprintf("%064x", seq), Body: []byte(`{"body":{"text":"hello"}}`)}, route.Message{LogID: "log", Seq: seq, StoredAt: 123456789, Header: map[string][]string{"Nats-Msg-Id": {"hostile"}, "Nats-TTL": {"1s"}}}
}

func result(t testing.TB, ch <-chan Result) Result {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("copy did not finish")
		return Result{}
	}
}

func send(t testing.TB, w *Writer, c route.Copy, m route.Message) Result {
	t.Helper()
	ch := make(chan Result, 1)
	w.Send(c, m, func(r Result) { ch <- r })
	return result(t, ch)
}

func held(t testing.TB, reads nats.JetStreamContext, session string) []native.CopyHeader {
	t.Helper()
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	var headers []native.CopyHeader
	for seq := uint64(1); seq <= info.State.LastSeq; seq++ {
		raw, err := reads.GetMsg("ENVOY_MAILBOXES", seq)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(raw.Subject, native.SessionMailboxPrefix+session+".") {
			continue
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			t.Fatal(err)
		}
		headers = append(headers, header)
	}
	return headers
}

func closeWriter(t testing.TB, w *Writer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Error(err)
	}
}

func TestConditionalCopyAcrossContexts(t *testing.T) {
	js, reads := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	first := send(t, w, c, m)
	if first.Answer.Outcome != Stored || first.Answer.Seq != 1 || first.Before != 0 {
		t.Fatalf("first copy: %+v", first)
	}
	stored, err := reads.GetMsg("ENVOY_MAILBOXES", first.Answer.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if first.At <= 0 || first.At > stored.Time.UnixNano() {
		t.Fatalf("publish-start time = %d, want a lower bound of server time %d", first.At, stored.Time.UnixNano())
	}
	if len(stored.Header) != 11 || stored.Header.Get("Nats-Msg-Id") != "" || stored.Header.Get("Nats-TTL") != "" || !bytes.Equal(stored.Data, c.Body) {
		t.Fatalf("stored copy: %+v", stored)
	}
	if stored.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "notifications.envoy.mailbox.session.session.*" {
		t.Fatalf("condition subject: %v", stored.Header)
	}
	c.Context = strings.Repeat("b", 64)
	c.MessageID, m.Seq, c.FirstSubject = fmt.Sprintf("%064x", 2), 2, "notifications.agent.first"
	second := send(t, w, c, m)
	if second.Answer.Outcome != Stored || second.Before != 1 || second.Answer.Seq != 2 {
		t.Fatalf("second context copy: %+v", second)
	}
	if headers := held(t, reads, c.Session); len(headers) != 2 || headers[0].FirstSubject != "" || headers[1].FirstSubject != c.FirstSubject {
		t.Fatalf("the copies' first names: %+v, want none and %s", headers, c.FirstSubject)
	}
	stale := &nats.Msg{Subject: native.SessionMailboxPrefix + "session." + strings.Repeat("a", 64), Header: nats.Header{jetstream.ExpectedLastSubjSeqHeader: {"1"}, jetstream.ExpectedLastSubjSeqSubjHeader: {native.SessionMailboxPrefix + "session.*"}}, Data: []byte("stale")}
	_, err = js.PublishMsg(context.Background(), stale, jetstream.WithRetryAttempts(0))
	if at, numbered := refusedAt(err); !wrongLast(err) || !numbered || at != 2 {
		t.Fatalf("stale condition: refused at %d (%t), %v; want the number of the second copy", at, numbered, err)
	}
}

func TestNumberedRefusalSettlesAndRetries(t *testing.T) {
	js, reads := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if r := send(t, w, c, m); r.Answer.Outcome != Stored {
		t.Fatal(r)
	}
	other := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, other)
	other.Known("session", 1, time.Now().UnixNano())
	c.Context, c.MessageID, m.Seq = strings.Repeat("b", 64), fmt.Sprintf("%064x", 2), 2
	if r := send(t, other, c, m); r.Answer.Outcome != Stored {
		t.Fatal(r)
	}
	c.MessageID, m.Seq = fmt.Sprintf("%064x", 3), 3
	r := send(t, w, c, m)
	if r.Answer.Outcome != Stored || r.Answer.Seq != 3 || r.Before != 2 {
		t.Fatalf("settled copy: %+v", r)
	}
	stored, err := reads.GetMsg("ENVOY_MAILBOXES", r.Answer.Seq)
	if err != nil || stored.Header.Get("Envoy-Mailbox-Before") != "2" {
		t.Fatalf("settled condition: %+v, %v", stored, err)
	}
}

func TestFormerOwnerCopyIsNotRepeated(t *testing.T) {
	js, reads := clusterWriter(t)
	old := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, old)
	c, m := copyFor("session", strings.Repeat("a", 64), 10)
	if r := send(t, old, c, m); r.Answer.Outcome != Stored {
		t.Fatal(r)
	}
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c.Context = strings.Repeat("b", 64)
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Outcome != Stored || got.Answer.Seq != 1 || info.State.Msgs != 1 {
		t.Fatalf("former owner's copy repeated: %+v, %+v", got, info.State)
	}
}

type intercepted struct {
	jetstream.JetStream
	publish func(context.Context, *nats.Msg, ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

func (j intercepted) PublishMsg(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return j.publish(ctx, m, opts...)
}

func TestLostAnswerFindsOwnCopy(t *testing.T) {
	js, reads := clusterWriter(t)
	var once sync.Once
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		ack, err := js.PublishMsg(ctx, m, opts...)
		once.Do(func() {
			if err == nil {
				ack, err = nil, nats.ErrTimeout
			}
		})
		return ack, err
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	got := send(t, w, c, m)
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Outcome != Stored || got.Answer.Seq != 1 || info.State.Msgs != 1 {
		t.Fatalf("lost answer repeated or unresolved: %+v, %+v", got, info.State)
	}
}

func TestNoNumberRefusalRetries(t *testing.T) {
	js, _ := clusterWriter(t)
	var once sync.Once
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, m *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		refuse := false
		once.Do(func() { refuse = true })
		if refuse {
			return nil, &jetstream.APIError{Code: 400, ErrorCode: 10071, Description: "wrong last sequence"}
		}
		return js.PublishMsg(ctx, m, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Stored {
		t.Fatalf("no-number refusal was not retried: %+v", got)
	}
}

func TestSessionOrderAndOtherSessionsPass(t *testing.T) {
	js, reads := clusterWriter(t)
	held, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if msg.Header.Get("Envoy-Message-Id") == fmt.Sprintf("%064x", 1) && strings.Contains(msg.Subject, ".held.") {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	w.Known("held", 0, time.Now().UnixNano())
	w.Known("passing", 0, time.Now().UnixNano())
	c, m := copyFor("held", strings.Repeat("a", 64), 1)
	done := make(chan Result, 3)
	w.Send(c, m, func(r Result) { done <- r })
	<-held
	c.MessageID, m.Seq = fmt.Sprintf("%064x", 2), 2
	w.Send(c, m, func(r Result) { done <- r })
	c.Session = "passing"
	w.Send(c, m, func(r Result) { done <- r })
	select {
	case r := <-done:
		if r.Copy.Session != "passing" {
			t.Fatalf("held session blocked another: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("one held answer delayed an unrelated session's copy")
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 1 {
		t.Fatalf("second copy overtook held one: %+v, %v", info, err)
	}
	release <- struct{}{}
	first, second := result(t, done), result(t, done)
	if first.Copy.MessageID != fmt.Sprintf("%064x", 1) || second.Copy.MessageID != fmt.Sprintf("%064x", 2) || second.Before != first.Answer.Seq {
		t.Fatalf("session order: %+v, %+v", first, second)
	}
	closeWriter(t, w)
}

func TestQuietBrakeKeepsEncounterOrder(t *testing.T) {
	js, _ := clusterWriter(t)
	started := make(chan string, 4)
	release := make(chan struct{})
	defer close(release)
	var mu sync.Mutex
	seen := make(map[string]bool)
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		mu.Lock()
		first := !seen[msg.Subject]
		seen[msg.Subject] = true
		mu.Unlock()
		if first {
			started <- msg.Subject
		}
		if strings.Contains(msg.Subject, ".quiet1.") {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	for _, sid := range []string{"quiet1", "quiet2", "quiet3"} {
		w.Known(sid, 0, time.Now().Add(-3*time.Minute).UnixNano())
	}
	w.Known("hot", 0, time.Now().UnixNano())
	done := make(chan Result, 4)
	for _, sid := range []string{"quiet1", "quiet2", "quiet3", "hot"} {
		c, m := copyFor(sid, strings.Repeat("a", 64), 1)
		w.Send(c, m, func(r Result) { done <- r })
		if sid == "quiet1" {
			testwait.Receive(t, "the copy of quiet1 to start", started)
		}
	}
	if name := testwait.Receive(t, "the copy of hot to start", started); !strings.Contains(name, ".hot.") {
		t.Fatalf("quiet brake let a second quiet copy through: %s", name)
	}
	if r := result(t, done); r.Copy.Session != "hot" {
		t.Fatalf("quiet brake blocked hot session: %+v", r)
	}
	select {
	case name := <-started:
		t.Fatalf("quiet brake let a second quiet copy through: %s", name)
	default:
	}
	release <- struct{}{}
	if name := testwait.Receive(t, "the copy of quiet2 to start", started); !strings.Contains(name, ".quiet2.") {
		t.Fatalf("quiet order: %s", name)
	}
	if name := testwait.Receive(t, "the copy of quiet3 to start", started); !strings.Contains(name, ".quiet3.") {
		t.Fatalf("quiet order: %s", name)
	}
	for range 3 {
		result(t, done)
	}
	closeWriter(t, w)
}

type moved struct {
	jetstream.JetStream
	conn *nats.Conn
}

func (m *moved) Conn() *nats.Conn { return m.conn }

func TestAReadGoesOverTheConnectionThatTheHandleHasThen(t *testing.T) {
	js, _ := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox"})
	defer closeWriter(t, w)
	c, m := copyFor("session", strings.Repeat("a", 64), 1)
	stored := send(t, w, c, m).Answer.Seq
	handle := &moved{JetStream: js, conn: testnats.Connect(t, js.Conn().ConnectedUrl())}
	mail, err := NewMailboxes(handle, "ENVOY_MAILBOXES", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handle.conn.Close()
	if _, err := mail.Newest(t.Context(), "session"); !unanswered.Is(err) {
		t.Errorf("a read on a connection that has closed: %v, want an error that is asked again", err)
	}
	handle.conn = testnats.Connect(t, js.Conn().ConnectedUrl())
	defer handle.conn.Close()
	if found, err := mail.Newest(t.Context(), "session"); err != nil || found.Sequence != stored {
		t.Errorf("a read on the next connection: %+v %v, want entry %d", found, err, stored)
	}
}

func TestTheQuietBrakeTakesItsNextLimitAtOnce(t *testing.T) {
	js, _ := clusterWriter(t)
	release := make(chan struct{})
	transport := intercepted{JetStream: js}
	transport.publish = func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		<-release
		return js.PublishMsg(ctx, msg, opts...)
	}
	w := New(transport, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	open := func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.quiet
	}
	done := make(chan Result, 4)
	for _, sid := range []string{"quiet1", "quiet2", "quiet3", "quiet4"} {
		c, m := copyFor(sid, strings.Repeat("a", 64), 1)
		w.Send(c, m, func(r Result) { done <- r })
	}
	for _, limit := range []int{1, 3} {
		w.SetQuietOpen(limit)
		if got := open(); got != limit {
			t.Errorf("%d copies for quiet sessions are open under the limit %d", got, limit)
		}
	}
	close(release)
	for range 4 {
		if r := result(t, done); r.Answer.Outcome != Stored {
			t.Errorf("a copy that waited for its turn: %+v", r)
		}
	}
}

func TestInvalidSubjectDoesNotPublish(t *testing.T) {
	js, reads := clusterWriter(t)
	w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
	defer closeWriter(t, w)
	c, m := copyFor("bad.session", strings.Repeat("a", 64), 1)
	if got := send(t, w, c, m); got.Answer.Outcome != Unknown || got.Cause != InvalidCopy || got.Err == nil {
		t.Fatalf("invalid subject accepted: %+v", got)
	}
	info, err := reads.StreamInfo("ENVOY_MAILBOXES")
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("invalid copy published: %+v, %v", info, err)
	}
}

func BenchmarkCopies(b *testing.B) {
	js, _ := clusterWriter(b)
	round := 0
	for _, sessions := range []int{1, 100, 1000} {
		b.Run(strconv.Itoa(sessions), func(b *testing.B) {
			w := New(js, Config{MailboxID: "mailbox", QuietOpen: 1})
			round++
			session := func(i int) string { return fmt.Sprintf("r%d-%d", round, i%sessions) }
			for i := range sessions {
				w.Known(session(i), 0, time.Now().UnixNano())
			}
			var wg sync.WaitGroup
			var mu sync.Mutex
			var failed error
			wg.Add(b.N)
			b.ResetTimer()
			for i := range b.N {
				c, m := copyFor(session(i), strings.Repeat("a", 64), uint64(i+1))
				w.Send(c, m, func(r Result) {
					if r.Answer.Outcome != Stored {
						mu.Lock()
						failed = fmt.Errorf("copy not stored: %w", r.Err)
						mu.Unlock()
					}
					wg.Done()
				})
			}
			stored := make(chan struct{})
			go func() { wg.Wait(); close(stored) }()
			select {
			case <-stored:
			case <-time.After(time.Minute):
				w.cancel()
				b.Fatalf("%d copies of %d sessions did not end in a minute", b.N, sessions)
			}
			b.StopTimer()
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "copies/s")
			closeWriter(b, w)
			if failed != nil {
				b.Fatal(failed)
			}
		})
	}
}
