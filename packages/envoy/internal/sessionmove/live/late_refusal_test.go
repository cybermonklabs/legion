package live

import (
	"context"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const lateRefusalToken = "the-token-of-the-late-refusal-test"

type lateRefusalHub struct {
	hub     *Hub
	server  *testnats.Granted
	hold    *testnats.ReplyHold
	admin   *nats.Conn
	js      nats.JetStreamContext
	subject string
	release func()
	handled <-chan error
}

func lateRefusalGrant(publish ...string) testnats.GrantedUser {
	return testnats.GrantedUser{User: natscred.ServiceUser, Password: lateRefusalToken, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append([]string{"$JS.API.INFO"}, publish...)},
		Subscribe: testnats.GrantRules{Allow: natsgrant.SessionMove().Subscribe},
	}}
}

func openLateHub(t *testing.T) *lateRefusalHub {
	t.Helper()
	server := testnats.StartGranted(t, lateRefusalGrant())
	admin, err := nats.Connect(server.AdminURL)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "LATE", Subjects: []string{"late.stored.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make the stream LATE: %v", err)
	}
	hold := testnats.StartReplyHold(t, server.URL())
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(lateRefusalToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := Open([]string{hold.URL()}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatalf("open the hub: %v", err)
	}
	t.Cleanup(hub.Close)
	release, handled := holdHubErrors(t, hub.conn)
	return &lateRefusalHub{hub: hub, server: server, hold: hold, admin: admin, js: js, release: release, handled: handled}
}

func newLateRefusalHub(t *testing.T, subject string, also ...string) *lateRefusalHub {
	t.Helper()
	r := openLateHub(t)
	r.subject = subject
	asked, stop := context.WithCancel(testwait.Context(t))
	earlier := make(chan error, 1)
	go func() {
		_, err := r.hub.conn.RequestWithContext(asked, subject, nil)
		earlier <- err
	}()
	testwait.Until(t, "the connection to read the server's refusal of the earlier request to "+subject, func() (error, bool) {
		last := r.hub.conn.LastError()
		if last == nil {
			return nil, false
		}
		refused, ok := bus.RefusedPublishSubject(last)
		return last, ok && refused == subject
	})
	stop()
	testwait.Receive(t, "the earlier request to end with its caller", earlier)

	conn := r.hub.conn
	r.server.Regrant(t, lateRefusalGrant(append([]string{subject}, also...)...))
	if r.hub.conn != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the grant came with a new connection, so the earlier refusal is not on the connection of the later request and the test proves nothing")
	}
	return r
}

func holdHubErrors(t *testing.T, conn *nats.Conn) (release func(), handled <-chan error) {
	t.Helper()
	handle, gate, passed := conn.ErrorHandler(), make(chan struct{}), make(chan error, 16)
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		<-gate
		handle(nc, sub, err)
		passed <- err
	})
	return release, passed
}

func (r *lateRefusalHub) deliver(t *testing.T) {
	t.Helper()
	r.release()
	for {
		got := testwait.Receive(t, "the hub to handle the earlier refusal of "+r.subject, r.handled)
		if refused, ok := bus.RefusedPublishSubject(got); ok && refused == r.subject {
			return
		}
	}
}

type lateHubAnswer struct {
	reply *nats.Msg
	err   error
	left  time.Duration
}

func (r *lateRefusalHub) send(t *testing.T, msg *nats.Msg) <-chan lateHubAnswer {
	t.Helper()
	return r.sendWithin(t, msg, 0)
}

func (r *lateRefusalHub) sendWithin(t *testing.T, msg *nats.Msg, budget time.Duration) <-chan lateHubAnswer {
	t.Helper()
	answered := make(chan lateHubAnswer, 1)
	ctx := testwait.Context(t)
	if budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		t.Cleanup(cancel)
	}
	go func() {
		reply, err := r.hub.Request(ctx, msg)
		deadline, _ := ctx.Deadline()
		answered <- lateHubAnswer{reply: reply, err: err, left: time.Until(deadline)}
	}()
	return answered
}

func (r *lateRefusalHub) request(t *testing.T) <-chan lateHubAnswer {
	t.Helper()
	return r.send(t, &nats.Msg{Subject: r.subject})
}

func (r *lateRefusalHub) answerWith(t *testing.T, respond func(msg *nats.Msg)) {
	t.Helper()
	if _, err := r.admin.Subscribe(r.subject, respond); err != nil {
		t.Fatalf("answer %s: %v", r.subject, err)
	}
	if err := r.admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

// TestAnEarlierRequestsRefusalDoesNotDenyALaterRequest gives the hub the report of an earlier request's
// refusal of a subject while a later request to the subject is open. The grant permits the later
// request, so the refusal is not its own and denies nothing: a read that is safe to send twice gets
// the server's answer, and any other request gets its own reply or an uncertain outcome. It catches a
// hub that gives a refusal to each request of its subject that is open when the hub hears it, which
// then ends the later request with sessionmove.ErrDenied, so a move says that it wrote nothing where
// its write may be stored.
func TestAnEarlierRequestsRefusalDoesNotDenyALaterRequest(t *testing.T) {
	t.Parallel()
	t.Run("a read that is safe to send twice", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "$JS.API.STREAM.INFO.LATE")
		held := r.hold.Hold(r.subject)
		answered := r.request(t)
		testwait.Receive(t, "the hold to drop the server's answer to the later read", held.Withheld())
		r.hold.Release()
		r.deliver(t)
		got := testwait.Receive(t, "the later read's answer", answered)
		if errors.Is(got.err, sessionmove.ErrDenied) {
			t.Fatalf("the permitted read answered %v: the earlier request's refusal denied it", got.err)
		}
		if got.err != nil || got.reply == nil || !strings.Contains(string(got.reply.Data), "stream_info_response") {
			t.Fatalf("the permitted read answered %v, %v, want the server's answer from its second send", got.reply, got.err)
		}
	})
	t.Run("a request with no message id", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "late.refusal.asked")
		reached, respond := make(chan struct{}), make(chan struct{})
		reach := sync.OnceFunc(func() { close(reached) })
		r.answerWith(t, func(msg *nats.Msg) {
			reach()
			<-respond
			_ = msg.Respond([]byte("answered"))
		})
		answered := r.request(t)
		testwait.Receive(t, "the later request to reach its responder", reached)
		r.deliver(t)
		close(respond)
		got := testwait.Receive(t, "the later request's answer", answered)
		if errors.Is(got.err, sessionmove.ErrDenied) {
			t.Fatalf("the permitted request answered %v: the earlier request's refusal denied it", got.err)
		}
		if got.err == nil {
			if got.reply == nil || string(got.reply.Data) != "answered" {
				t.Fatalf("the permitted request answered %v, want the responder's reply", got.reply)
			}
			return
		}
		if !errors.Is(got.err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("the permitted request answered %v, want the responder's reply or an outcome that may have been taken", got.err)
		}
	})
}

// TestARefusalHandledBeforeTheSendStopsNoRequest gives the hub the report of an earlier request's
// refusal of a subject after a later request to the subject began and before the hub sent it. The
// grant permits the later request, so it must go out: a read that is safe to send twice gets the
// server's answer, and any other request gets its responder's reply. It catches a hub whose refusal
// watch ends a request that it has not sent yet, so that a request that no refusal of its own met
// fails unsent.
func TestARefusalHandledBeforeTheSendStopsNoRequest(t *testing.T) {
	t.Parallel()
	beforeTheSend := func(t *testing.T, r *lateRefusalHub) <-chan lateHubAnswer {
		t.Helper()
		sending, sent := make(chan struct{}), make(chan struct{})
		send := sync.OnceFunc(func() { close(sent) })
		t.Cleanup(send)
		var once sync.Once
		r.hub.sending = func(ctx context.Context) {
			once.Do(func() {
				close(sending)
				<-sent
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			})
		}
		answered := r.request(t)
		testwait.Receive(t, "the later request to begin its send", sending)
		r.deliver(t)
		send()
		return answered
	}
	t.Run("a read that is safe to send twice", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "$JS.API.STREAM.INFO.LATE")
		got := testwait.Receive(t, "the later read's answer", beforeTheSend(t, r))
		if got.err != nil || got.reply == nil || !strings.Contains(string(got.reply.Data), "stream_info_response") {
			t.Fatalf("the permitted read answered %v, %v, want the server's answer", got.reply, got.err)
		}
	})
	t.Run("a request with no message id", func(t *testing.T) {
		t.Parallel()
		r := newLateRefusalHub(t, "late.refusal.asked")
		r.answerWith(t, func(msg *nats.Msg) { _ = msg.Respond([]byte("answered")) })
		got := testwait.Receive(t, "the later request's answer", beforeTheSend(t, r))
		if got.err != nil || got.reply == nil || string(got.reply.Data) != "answered" {
			t.Fatalf("the permitted request answered %v, %v, want the responder's reply: the earlier request's refusal stopped it before it went out", got.reply, got.err)
		}
	})
}

// TestARefusalStillQueuedDeniesARead holds every error report of the hub's connection from the hub for
// as long as a read that the grant refuses is open: nats.go has read the server's refusal, and its
// report waits behind another. The read is safe to send twice, so the hub sends it again on a
// connection of its own once it goes unanswered, and the refusal there is the read's own:
// sessionmove.ErrDenied. It catches a hub that learns of a refusal only from its connection's reports,
// which ends such a read unanswered, and one whose first send takes all of a short caller deadline, so
// that no time is left for the second.
func TestARefusalStillQueuedDeniesARead(t *testing.T) {
	t.Parallel()
	for name, budget := range map[string]time.Duration{"with the test's time": 0, "within a caller deadline of 4s": 4 * time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := openLateHub(t)
			r.subject = "$JS.API.STREAM.INFO.LATE"
			got := testwait.Receive(t, "the refused read's outcome", r.sendWithin(t, &nats.Msg{Subject: r.subject}, budget))
			if !errors.Is(got.err, sessionmove.ErrDenied) {
				t.Fatalf("the read that the grant refuses answered %v, %v, want sessionmove.ErrDenied", got.reply, got.err)
			}
			if refused, ok := bus.RefusedPublishSubject(r.hub.conn.LastError()); !ok || refused != r.subject {
				t.Fatalf("the hub's connection read no refusal of %s (its last error is %v), so the test proves nothing", r.subject, r.hub.conn.LastError())
			}
		})
	}
}

// TestAReadWhoseReplySubscriptionIsRefusedIsDenied gives the hub's login the right to send a read and
// no right to subscribe under natsgrant.SessionMoveInbox, where the hub's answers come. The read goes
// unanswered on the hub's connection, and its second send, on a connection of its own, finds its reply
// subscription refused, which is the read's own refusal: sessionmove.ErrDenied. It catches a hub that
// denies a read only for a refused publish, so that a move whose login may not hear its answers reads
// again until its caller ends.
func TestAReadWhoseReplySubscriptionIsRefusedIsDenied(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.LATE"
	server := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ServiceUser, Password: lateRefusalToken, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"$JS.API.INFO", subject}},
		Subscribe: testnats.GrantRules{Allow: []string{natsgrant.ReplyRoot + "._another_tool.>"}},
	}})
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(lateRefusalToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := Open([]string{server.URL()}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatalf("open the hub: %v", err)
	}
	t.Cleanup(hub.Close)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 4*time.Second)
	defer cancel()
	if reply, err := hub.Request(ctx, &nats.Msg{Subject: subject}); !errors.Is(err, sessionmove.ErrDenied) {
		t.Fatalf("the read whose reply subscription the grant refuses answered %v, %v, want sessionmove.ErrDenied", reply, err)
	}
	if last := hub.conn.LastError(); last == nil || !strings.Contains(last.Error(), `Subscription to "`+natsgrant.SessionMoveInbox+".") {
		t.Fatalf("the hub's connection read no refusal of a subscription under %s (its last error is %v), so the test proves nothing", natsgrant.SessionMoveInbox, last)
	}
}

// TestAHubWhoseConnectionClosedForGoodWritesNoRecord closes the hub's connection for good, as nats.go
// does on a login that the server refuses twice, and sends a write of a move's record. The write fails
// with nats.ErrConnectionClosed, and the stream holds no write. It catches a hub that sends the write on
// a connection of its own whatever became of its own connection, so a move stores a record that none of
// its later reads can follow.
func TestAHubWhoseConnectionClosedForGoodWritesNoRecord(t *testing.T) {
	t.Parallel()
	s := livetest.Start(t, "")
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(livetest.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := Open([]string{s.URL}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatalf("open the hub: %v", err)
	}
	t.Cleanup(hub.Close)
	hub.conn.Close()
	subject := recordSubject + livetest.Session
	if reply, err := hub.Request(testwait.Context(t), &nats.Msg{Subject: subject, Data: []byte("a record")}); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the write after the hub's connection closed answered %v, %v, want nats.ErrConnectionClosed", reply, err)
	}
	if stored, err := s.JS.GetLastMsg(recordStream, subject); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the stream holds %v, %v after the write, want no message", stored, err)
	}
}

// TestAChunkedReadSendsEachRequestAgainAlone reads two keys from a bucket's leader in one read of the
// hub's, as a record in chunks is read, while an earlier request's refusal of the reads' subject comes
// in during the first request. Only that request is uncertain, so only it goes out again on a
// connection of its own, as the one publish there. It catches a hub that sends the whole read again on
// one connection, where a refusal of the second request would be taken as the first one's.
func TestAChunkedReadSendsEachRequestAgainAlone(t *testing.T) {
	t.Parallel()
	const bucket = "LATEROWS"
	r := newLateRefusalHub(t, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	kv, err := r.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", bucket, err)
	}
	for key, value := range map[string]string{"head": "one", "chunk": "two"} {
		if _, err := kv.PutString(key, value); err != nil {
			t.Fatalf("store %s: %v", key, err)
		}
	}
	var mu sync.Mutex
	var repeats []*nats.Conn
	dial := r.hub.dial
	r.hub.dial = func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := dial(ctx, settings)
		if nc != nil {
			mu.Lock()
			repeats = append(repeats, nc)
			mu.Unlock()
		}
		return nc, err
	}
	type rows struct {
		values []string
		err    error
	}
	held := r.hold.Hold(r.subject)
	read := make(chan rows, 1)
	go func() {
		values, err := readRow(testwait.Context(t), r.hub, bucket, func(ctx context.Context, kv bus.KeyValue) ([]string, error) {
			var values []string
			for _, key := range []string{"head", "chunk"} {
				entry, err := kv.ReadFromLeader(ctx, key)
				if err != nil {
					return nil, err
				}
				values = append(values, string(entry.Value))
			}
			return values, nil
		})
		read <- rows{values: values, err: err}
	}()
	testwait.Receive(t, "the hold to drop the server's answer to the first request", held.Withheld())
	r.hold.Release()
	r.deliver(t)
	got := testwait.Receive(t, "the read's answer", read)
	if got.err != nil || strings.Join(got.values, ",") != "one,two" {
		t.Fatalf("the read answered %q, %v, want one,two", got.values, got.err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(repeats) == 0 {
		t.Fatal("no request went out again on a connection of its own, so the test proves nothing")
	}
	for n, nc := range repeats {
		if sent := nc.Stats().OutMsgs; sent != 1 {
			t.Errorf("connection %d of its own carried %d publishes, want 1: the hub sent more than one request again on it", n+1, sent)
		}
	}
}

// TestAStoredRecordWriteWhoseAnswerIsLostIsNoDenial writes a move's record while the reply hold drops
// the stream's acknowledgement, so the stream stores the write and the hub hears nothing. The grant
// then refuses the record's subject, and the hub hears an earlier request's refusal of it. The write
// is stored, so its outcome must not be sessionmove.ErrDenied, which makes a move say that it wrote
// nothing, the write must go out once, as the one publish of one connection of its own, and it must
// leave its caller time to read the record back. It catches a hub that takes the earlier refusal as the
// write's, one that sends the write again, and one whose write waits out all of its caller's time.
func TestAStoredRecordWriteWhoseAnswerIsLostIsNoDenial(t *testing.T) {
	t.Parallel()
	r := newLateRefusalHub(t, recordSubject+"late")
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: recordStream, Subjects: []string{recordSubject + ">"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("make the stream %s: %v", recordStream, err)
	}
	var mu sync.Mutex
	var own []*nats.Conn
	dial := r.hub.dial
	r.hub.dial = func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
		nc, err := dial(ctx, settings)
		if nc != nil {
			mu.Lock()
			own = append(own, nc)
			mu.Unlock()
		}
		return nc, err
	}
	held := r.hold.Hold(r.subject)
	write := &nats.Msg{Subject: r.subject, Data: []byte("the record"), Header: nats.Header{}}
	write.Header.Set(nats.ExpectedLastSubjSeqHdr, "0")
	const budget = 5 * time.Second
	shared := r.hub.conn.Stats().OutMsgs
	answered := r.sendWithin(t, write, budget)
	testwait.Receive(t, "the hold to drop the stream's acknowledgement of the write", held.Withheld())
	stored := testwait.Until(t, "the stream to store the write", func() (*nats.RawStreamMsg, bool) {
		msg, err := r.js.GetLastMsg(recordStream, r.subject)
		return msg, err == nil
	})
	r.server.Regrant(t, lateRefusalGrant())
	r.deliver(t)
	got := testwait.Receive(t, "the write's outcome", answered)
	if errors.Is(got.err, sessionmove.ErrDenied) {
		t.Fatalf("the write that the stream stored as message %d answered %v", stored.Sequence, got.err)
	}
	if got.err == nil {
		t.Fatalf("the write answered %v with no error, though the hold dropped its acknowledgement, so the test proves nothing", got.reply)
	}
	if got.left < budget*2/5 {
		t.Fatalf("the write whose acknowledgement was lost left its caller %s of %s, too little to read the record back", got.left.Round(time.Millisecond), budget)
	}
	if _, err := r.js.GetMsg(recordStream, stored.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the stream holds a message after the write's (%v): the write went out twice", err)
	}
	if sent := r.hub.conn.Stats().OutMsgs - shared; sent != 0 {
		t.Errorf("the hub's connection carried %d publishes during the write, want none: the write goes out on a connection of its own", sent)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(own) != 1 {
		t.Fatalf("the write opened %d connections of its own, want 1: it went out more than once", len(own))
	}
	if sent := own[0].Stats().OutMsgs; sent != 1 {
		t.Errorf("the write's connection of its own carried %d publishes, want 1", sent)
	}
}

type recordCall struct {
	write    bool
	at       time.Time
	deadline time.Time
	err      error
}

type loggedRecords struct {
	sessionmove.Records
	mu    sync.Mutex
	calls []recordCall
}

func (l *loggedRecords) note(ctx context.Context, write bool, at time.Time, err error) {
	deadline, _ := ctx.Deadline()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, recordCall{write: write, at: at, deadline: deadline, err: err})
}

func (l *loggedRecords) Read(ctx context.Context, sessionID string) (sessionmove.Entry, error) {
	at := time.Now()
	entry, err := l.Records.Read(ctx, sessionID)
	l.note(ctx, false, at, err)
	return entry, err
}

func (l *loggedRecords) Write(ctx context.Context, record native.Transfer, revision uint64) (uint64, error) {
	at := time.Now()
	stored, err := l.Records.Write(ctx, record, revision)
	l.note(ctx, true, at, err)
	return stored, err
}

func (l *loggedRecords) made() []recordCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

type heldSignIn struct {
	path  sessionmove.Path
	asked chan sessionmove.Request
}

func (s heldSignIn) Read(context.Context, string) (sessionmove.Path, error) { return s.path, nil }

func (s heldSignIn) Change(ctx context.Context, _ string, request sessionmove.Request) (sessionmove.Answer, error) {
	select {
	case s.asked <- request:
	default:
	}
	<-ctx.Done()
	return sessionmove.Answer{}, &sessionmove.Unanswered{Err: ctx.Err()}
}

// TestAMoveReadsBackItsRecordWriteWhoseAnswerIsLost runs a move that takes over an open record while
// the reply hold drops the stream's acknowledgement of the move's write of the record, so the stream
// stores the write and the move hears nothing. The grant then refuses the record's subject, and the
// hub hears an earlier request's refusal of it. The move's next call to its records after the write
// must be a read of the record under the write's own deadline, which the move sets at its record
// timeout, and the move must then go on as the holder of the stored record: it asks the sign-in
// service, it writes the record once, and no call of it answers sessionmove.ErrDenied. It catches a
// move that skips the read back and writes the record again after its wait, where the second copy
// meets the new grant and the move ends with no_right though its first write is stored, and one that
// takes the lost acknowledgement as a denial.
func TestAMoveReadsBackItsRecordWriteWhoseAnswerIsLost(t *testing.T) {
	t.Parallel()
	read := "$JS.API.STREAM.MSG.GET." + recordStream
	r := newLateRefusalHub(t, recordSubject+livetest.Session, read)
	kv, err := r.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: native.TransfersBucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("make the bucket %s: %v", native.TransfersBucket, err)
	}
	at, link := time.Date(2026, 12, 31, 10, 2, 11, 0, time.UTC), strings.Repeat("a", 64)
	open := native.Transfer{
		State: native.TransferOpen, SessionID: livetest.Session, TransferID: strings.Repeat("1", 32), To: native.SideNative, OpenedAt: at, Log: "log-one",
		Step: native.TransferStepAsk, StepSince: at, PathLink: link, Request: &native.TransferRequest{To: native.SideNative, After: link},
		Run: strings.Repeat("2", 32),
	}
	raw, err := native.EncodeTransfer(open)
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := kv.Put(livetest.Session, raw)
	if err != nil {
		t.Fatalf("store the open record: %v", err)
	}
	records := &loggedRecords{Records: r.hub.Records()}
	signIn := heldSignIn{asked: make(chan sessionmove.Request, 1), path: sessionmove.Path{
		Path: string(native.SideLegacy), Link: link, Programs: []native.Side{native.SideLegacy, native.SideNative}, Offered: true,
	}}
	run := strings.Repeat("3", 32)
	var progress strings.Builder
	mover := sessionmove.Mover{Records: records, OldSide: r.hub.OldSide(), SignIn: signIn, Clock: clock.Real(), NewID: func() string { return run }, Progress: &progress}
	held := r.hold.Hold(r.subject)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	ran, done := make(chan sessionmove.Result, 1), make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the move to end", done)
	})
	go func() {
		defer close(done)
		ran <- mover.Run(ctx, sessionmove.Command{Session: livetest.Session})
	}()
	testwait.Receive(t, "the hold to drop the stream's acknowledgement of the move's write", held.Withheld())
	stored := testwait.Until(t, "the stream to store the move's write", func() (nats.KeyValueEntry, bool) {
		entry, err := kv.Get(livetest.Session)
		return entry, err == nil && entry.Revision() > seeded
	})
	if record, err := native.DecodeTransfer(stored.Value()); err != nil || record.Run != run {
		t.Fatalf("the stream stored %+v, %v at revision %d, want the record of the move's run %s", record, err, stored.Revision(), run)
	}
	r.server.Regrant(t, lateRefusalGrant(read))
	r.deliver(t)
	isWrite := func(call recordCall) bool { return call.write }
	calls := testwait.Until(t, "the move's next call to its records after its write", func() ([]recordCall, bool) {
		calls := records.made()
		first := slices.IndexFunc(calls, isWrite)
		return calls, first >= 0 && len(calls) > first+1
	})
	first := slices.IndexFunc(calls, isWrite)
	write, next := calls[first], calls[first+1]
	switch {
	case write.err == nil:
		t.Fatal("the move's write answered no error, though the hold dropped its acknowledgement, so the test proves nothing")
	case errors.Is(write.err, sessionmove.ErrDenied):
		t.Fatalf("the move's write that the stream stored at revision %d answered %v", stored.Revision(), write.err)
	case write.deadline.IsZero():
		t.Fatal("the move's write had no deadline, so nothing bounds the time of its read back")
	}
	if next.write || !next.deadline.Equal(write.deadline) || !next.at.Before(write.deadline) {
		t.Fatalf("after its write answered %v, the move's next call to its records was a %s %s after the write began (under the write's deadline: %t), want a read of the record under that deadline, which ended %s after the write began: the move did not read back its write whose acknowledgement was lost",
			write.err, map[bool]string{false: "read", true: "write"}[next.write], next.at.Sub(write.at).Round(time.Millisecond), next.deadline.Equal(write.deadline), write.deadline.Sub(write.at).Round(time.Millisecond))
	}
	if next.err != nil {
		t.Fatalf("the move's read back of its write answered %v", next.err)
	}
	request := testwait.UntilBeforeAnswer(t, "the move to ask the sign-in service as the holder of the stored record", "the move", ran, func() (sessionmove.Request, bool) {
		select {
		case request := <-signIn.asked:
			return request, true
		default:
			return sessionmove.Request{}, false
		}
	})
	cancel()
	out := testwait.Receive(t, "the move to end once its caller ended", ran)
	if request.TransferID != open.TransferID || !strings.HasPrefix(out.Text, "still open: stopped while move "+open.TransferID) || strings.Contains(out.Text, "no_right") {
		t.Errorf("the move asked for %+v and ended with %d %q, want a request of move %s and a move stopped while it waited, with no denial\n%s", request, out.Code, out.Text, open.TransferID, progress.String())
	}
	writes := 0
	for _, call := range records.made() {
		if call.write {
			writes++
		}
		if errors.Is(call.err, sessionmove.ErrDenied) {
			t.Errorf("a call of the move to its records answered %v", call.err)
		}
	}
	if writes != 1 {
		t.Errorf("the move wrote its record %d times, want 1: a second copy can meet another grant after the first was stored", writes)
	}
}

// TestAReadWhoseConnectionIsLostIsSentAgainAlone loses the answer to a read that is safe to send twice,
// and then has the hub's connection log in again in place (nats.Conn.ForceReconnect, as the keeper of
// the hub's login does), which ends the read's first send with nats.ErrDisconnected while the caller has
// time left. The read goes out again on a connection of its own and gets the server's answer. It
// catches a hub that sends such a read again only where its wait ran out, and so fails a move's read on
// a lost connection that a new one answers.
func TestAReadWhoseConnectionIsLostIsSentAgainAlone(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.LATE"
	r := openLateHub(t)
	r.release()
	r.server.Regrant(t, lateRefusalGrant(subject))
	held := r.hold.Hold(subject)
	answered := r.send(t, &nats.Msg{Subject: subject})
	testwait.Receive(t, "the hold to drop the read's answer", held.Withheld())
	r.hold.Release()
	if err := r.hub.conn.ForceReconnect(); err != nil {
		t.Fatalf("log the hub's connection in again: %v", err)
	}
	got := testwait.Receive(t, "the read whose connection was lost", answered)
	if got.err != nil || got.reply == nil || !strings.Contains(string(got.reply.Data), `"name":"LATE"`) {
		t.Fatalf("the read whose connection was lost answered %v, %v, want the stream's info from its second send", got.reply, got.err)
	}
}

// TestARowReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheHubsConnectionLockIsHeld holds nats.go's lock
// of the hub's connection, as nats.go holds it through a reconnect's dial and handshake, and reads a row
// under a deadline of 2s. The read's first send ends at half of that, and the read gets the row on a
// connection of its own while the lock is still held. It catches a hub whose send of a read, or whose
// check of its connection before the second send, waits for that lock past the caller's time.
func TestARowReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheHubsConnectionLockIsHeld(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "LOCKED"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put("head", []byte("the head row")); err != nil {
		t.Fatal(err)
	}
	hub, err := connect("the hub", []string{url}, clock.Real(), nats.NoEcho(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	release := (&testnats.HandshakeHold{}).HoldWriteLockUnfrozen(t, hub.conn)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	type read struct {
		entry nats.KeyValueEntry
		err   error
	}
	done := make(chan read, 1)
	go func() {
		entry, err := readRow(ctx, hub, "LOCKED", func(ctx context.Context, kv bus.KeyValue) (nats.KeyValueEntry, error) {
			return kv.NewestFromLeader(ctx, "head")
		})
		done <- read{entry, err}
	}()
	got, ended := testwait.Within(done, 3*time.Second)
	testnats.RequireLockHeld(t, hub.conn)
	release()
	if !ended || got.err != nil || got.entry == nil || string(got.entry.Value()) != "the head row" {
		t.Fatalf("the read under a deadline of 2s with the connection lock held ended %v within 3s, with %v, %v; want the head row", ended, got.entry, got.err)
	}
}

// TestAReadLeftWaitingForTheHubsConnectionLockSendsTheBytesItWasGiven holds nats.go's lock of the hub's
// connection while a read that is safe to send twice gets its answer on a connection of its own, and then
// changes the bytes the caller gave the read before it lets the lock go. The first send, which waited for
// the lock, goes out once the lock is free, and both sends carry the bytes the read was given. It catches
// a hub whose send, left waiting for that lock after its caller returned, reads the caller's bytes then.
func TestAReadLeftWaitingForTheHubsConnectionLockSendsTheBytesItWasGiven(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.STREAM.INFO.LOCKED"
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "LOCKED", Subjects: []string{"locked"}}); err != nil {
		t.Fatal(err)
	}
	seen, err := admin.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	hub, err := connect("the hub", []string{url}, clock.Real(), nats.NoEcho(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	release := (&testnats.HandshakeHold{}).HoldWriteLockUnfrozen(t, hub.conn)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	msg := &nats.Msg{Subject: subject, Data: []byte(`{}`)}
	reply, err := hub.Request(ctx, msg)
	testnats.RequireLockHeld(t, hub.conn)
	copy(msg.Data, "[]")
	release()
	if err != nil || reply == nil {
		t.Fatalf("the read with the connection lock held answered %v, %v; want the stream's info", reply, err)
	}
	for n := range 2 {
		sent, err := seen.NextMsg(5 * time.Second)
		if err != nil || string(sent.Data) != "{}" {
			var data []byte
			if sent != nil {
				data = sent.Data
			}
			t.Fatalf("send %d of the read carried %q, %v; want the bytes the read was given, {}", n+1, data, err)
		}
	}
}

// TestANewSidesStoreReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheHubsConnectionLockIsHeld holds
// nats.go's lock of the hub's connection, as nats.go holds it through a reconnect's dial and
// handshake, and reads the log's state of the new side under a deadline of 2s. That read asks the
// connection for its state as it goes, which waits for the lock, so the first read ends at half of
// the caller's time and the read goes out again on a connection of its own, which answers while the
// lock is still held. It catches a first read that waits for that lock past the caller's time, so
// that the read on a connection of its own never starts.
func TestANewSidesStoreReadGetsItsAnswerOnAConnectionOfItsOwnWhileTheHubsConnectionLockIsHeld(t *testing.T) {
	t.Parallel()
	const drawn, before = "33333333333333333333333333333333", "11111111111111111111111111111111"
	s := livetest.Start(t, "")
	s.Fanout(t)
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	body, err := native.FanoutLoss{Value: drawn, Before: before, Through: 7, At: 1, StreamID: "log-one"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.JS.Publish("$KV."+native.FanoutBucket+"."+key, body); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(livetest.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub, err := Open([]string{s.URL}, natscred.ServiceFile(file, "--token-file"), clock.Real())
	if err != nil {
		t.Fatalf("open the hub: %v", err)
	}
	t.Cleanup(hub.Close)
	release := (&testnats.HandshakeHold{}).HoldWriteLockUnfrozen(t, hub.conn)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	type state struct {
		log sessionmove.LogState
		err error
	}
	done := make(chan state, 1)
	go func() {
		log, err := hub.NewSide(hub).Log(ctx)
		done <- state{log, err}
	}()
	got, ended := testwait.Within(done, 3*time.Second)
	testnats.RequireLockHeld(t, hub.conn)
	release()
	if !ended || got.err != nil || got.log.Unread != nil || got.log.ID != "log-one."+drawn {
		t.Fatalf("the read of the stores under a deadline of 2s with the connection lock held ended %t within 3s, with %+v, %v; want the log of the stores from a connection of its own", ended, got.log, got.err)
	}
}

// TestAReadOfTheStoresLostWithTheHubsConnectionGoesOutAgain pins which ends of a read that is safe to
// send twice take it to a connection of its own. A read that the bus lost with the connection it went
// out on (bus.ErrRequestLostWithConnection) is one of them: the answer can be on its way to a socket
// that is gone, so the read went unanswered and the caller still has its time.
func TestAReadOfTheStoresLostWithTheHubsConnectionGoesOutAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		err        error
		unanswered bool
	}{
		{"lost with its connection", fmt.Errorf("read the row: %w", bus.ErrRequestLostWithConnection), true},
		{"uncertain after a refusal of its subject", bus.ErrPublishUncertain, true},
		{"its time ran out", context.DeadlineExceeded, true},
		{"the connection was down", nats.ErrDisconnected, true},
		{"the reconnect buffer is full", nats.ErrReconnectBufExceeded, true},
		{"denied", bus.ErrPublishDenied, false},
		{"nobody serves the subject", nats.ErrNoResponders, false},
		{"the stream is missing", nats.ErrStreamNotFound, false},
	} {
		if got := leftUnanswered(row.err); got != row.unanswered {
			t.Errorf("a read of the stores that ended %q goes out again: %t, want %t", row.name, got, row.unanswered)
		}
	}
}
