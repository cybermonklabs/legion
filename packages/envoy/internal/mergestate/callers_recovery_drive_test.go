package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachMergeStatePassWhoseBucketCallTheDropLostAnswersTheLossAndTheNextPassRecovers(t *testing.T) {
	t.Parallel()
	const (
		bucket = bus.MergeStateBucket
		purge  = "$JS.API.STREAM.PURGE.KV_" + bucket
	)
	key := Key(testPR)
	write := "$KV." + bucket + "." + key
	read := "$JS.API.DIRECT.GET.KV_" + bucket + "." + write
	streamRead := "$JS.API.STREAM.INFO.KV_" + bucket
	topic := testPR
	topic.TopicOnly = true
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *passLossRig)
	}{
		{"KV.Create in the scan", func(t *testing.T, r *passLossRig) {
			r.requireLostPass(t, "Create", write, r.listener.Scan)
			r.requirePass(t, "the scan after the lost create", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Create in the reader's record of a canonical pull request", func(t *testing.T, r *passLossRig) {
			r.put(t, topic, func(rec *Record) {
				rec.Owe("")
				rec.InterestUntil = ms(r.now.Add(24 * time.Hour))
			})
			r.lose(t, "Create", write, r.readerPass)
			r.requireReadHeldBack(t, topic, "merge state repository resolution failed")
			r.now = r.now.Add(LadderWait)
			r.requirePass(t, "the reader's pass once the read held back is due", r.readerPass, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			if rec := r.record(t, topic); !rec.Resolved {
				t.Fatalf("the topic's record after the pass that read its canonical record again: %+v, want it resolved", rec)
			}
		}},
		{"KV.Get in the scan", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.requireLostPass(t, "Get", read, r.listener.Scan)
			r.requirePass(t, "the scan after the lost read", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Get in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Get", read, r.publishPass)
			if r.sent.published != 0 {
				t.Fatalf("the publish pass whose read was lost published %d events", r.sent.published)
			}
			r.requirePass(t, "the publish pass after the lost read", r.publishPass, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"KV.Get in the reader's claim", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Get", read, r.readerPass)
			r.requireLogged(t, "merge state read failed")
			r.requirePass(t, "the reader's pass after the lost read", r.readerPass, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireRead(t)
		}},
		{"KV.Update in the scan", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.requireLostPass(t, "Update", write, r.listener.Scan)
			r.requirePass(t, "the scan after the lost update", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Update in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Update", write, r.publishPass)
			if r.sent.published != 0 {
				t.Fatalf("the publish pass whose update was lost published %d events", r.sent.published)
			}
			r.requirePass(t, "the publish pass after the lost update", r.publishPass, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"KV.Update in the reader's claim", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Update", write, r.readerPass)
			r.requireLogged(t, "merge state read failed")
			if rec := r.record(t, testPR); rec.Claim == nil || rec.First != nil {
				t.Fatalf("the record after the reader's lost claim: %+v, want the claim the lost update landed and no read", rec)
			}
			r.now = r.now.Add(ClaimWait)
			r.requirePass(t, "the reader's pass once the claim the lost update landed has lapsed", r.readerPass, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireRead(t)
		}},
		{"KV.Delete in the scan's prune", func(t *testing.T, r *passLossRig) {
			r.listener.Subscribers = staticSubscribers{}
			r.put(t, testPR, func(rec *Record) { rec.Merged = true })
			r.requireLostPass(t, "Delete", purge, r.listener.Scan)
			r.requirePass(t, "the scan after the lost purge", r.listener.Scan, bucketCall{"Scan", AllKeys, nil})
			if _, _, err := r.bound.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("the record's read after the scan that followed the lost purge answered %v, want nats.ErrKeyNotFound", err)
			}
		}},
		{"KV.Delete in the scan's prune, a purge the server never received", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Merged = true })
			proxy := testnats.StartProxy(t, testnats.URL(t))
			t.Cleanup(proxy.Restore)
			client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(client.Close)
			listener := &Listener{Bucket: &Bound{Client: client}, Subscribers: staticSubscribers{}, Publisher: r.sent, Log: slog.New(slog.NewTextHandler(r.logs, nil))}
			withheld := proxy.Withhold(purge, "")
			t.Cleanup(withheld.Release)
			scanned := make(chan error, 1)
			go func() { scanned <- listener.Scan() }()
			testwait.Receive(t, "the proxy to hold the scan's purge back from the server", withheld.Held())
			proxy.Cut()
			if err := testwait.Receive(t, "the scan's answer once the drop cut its purge off", scanned); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("the scan whose purge the drop cut off answered %v, want the loss (bus.ErrRequestLostWithConnection)", err)
			}
			withheld.Release()
			if _, _, err := r.bound.Get(key); err != nil {
				t.Fatalf("the record's read after the purge the server never received answered %v, want the record still there", err)
			}
			proxy.Restore()
			testwait.Until(t, "the proxied client to reconnect once the proxy was restored", func() (string, bool) {
				return client.Connection().Status().String(), client.Connection().IsConnected()
			})
			if err := listener.Scan(); err != nil {
				t.Fatalf("the scan after the purge the server never received answered %v", err)
			}
			if _, _, err := r.bound.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("the record's read after the scan that followed the purge the server never received answered %v, want nats.ErrKeyNotFound: the next scan sends the purge again", err)
			}
		}},
		{"drainScan's read in the scan", func(t *testing.T, r *passLossRig) {
			r.requireLostPass(t, "Scan", streamRead, r.listener.Scan)
			r.requirePass(t, "the scan after the lost read of the stream", r.listener.Scan, bucketCall{"Scan", AllKeys, nil}, bucketCall{"Create", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"drainScan's read in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Scan", streamRead, r.publishPass)
			if r.sent.published != 0 {
				t.Fatalf("the publish pass whose read of the stream was lost published %d events", r.sent.published)
			}
			r.requirePass(t, "the publish pass after the lost read of the stream", r.publishPass, bucketCall{"Scan", AllKeys, nil}, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"drainScan's read in the reader's pass", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Scan", streamRead, r.readerPass)
			r.requireLogged(t, "merge state pass could not list the records")
			r.requirePass(t, "the reader's pass after the lost read of the stream", r.readerPass, bucketCall{"Scan", AllKeys, nil}, bucketCall{"Get", key, nil})
			r.requireRead(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newPassLossRig(t))
		})
	}
}

type passLossRig struct {
	hold     *testnats.ReplyHold
	conn     *nats.Conn
	bound    *Bound
	bucket   *lossBucket
	listener *Listener
	reader   *Reader
	sent     *memStream
	logs     *logtest.Buffer
	now      time.Time
	wait     context.Context
}

func newPassLossRig(t *testing.T) *passLossRig {
	t.Helper()
	ctx := testwait.Context(t)
	direct, err := bus.Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(direct.Close)
	if err := Open(ctx, direct, 1); err != nil {
		t.Fatalf("open the merge-state bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	bound := &Bound{Client: client}
	if _, err := bound.bucket(); err != nil {
		t.Fatalf("open the bucket's handle, so that a pass's scan sends no request for it: %v", err)
	}
	r := &passLossRig{hold: hold, conn: client.Connection(), bound: bound, sent: &memStream{stored: map[string]contracts.Envelope{}},
		logs: &logtest.Buffer{}, now: time.Now(), wait: ctx}
	r.bucket = &lossBucket{Bucket: r.bound, hold: r.hold}
	log := slog.New(slog.NewTextHandler(r.logs, nil))
	r.listener = &Listener{Bucket: r.bucket, Subscribers: staticSubscribers{testPR: {"s1"}}, Publisher: r.sent, Log: log}
	r.reader = &Reader{Bucket: func() (Bucket, error) { return r.bucket, nil }, GitHub: &countingGitHub{}, Now: func() time.Time { return r.now }, Log: log,
		NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{testPR}, nil })}
	return r
}

func (r *passLossRig) readerPass() error {
	r.reader.Pass(r.wait)
	return nil
}

func (r *passLossRig) publishPass() error { return r.listener.PublishPending(r.wait) }

func (r *passLossRig) lose(t *testing.T, method, prefix string, pass func() error) error {
	t.Helper()
	loss := &bucketLoss{method: method, prefix: prefix,
		held: make(chan *testnats.HeldReplies, 1), answered: make(chan error, 1), resume: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(loss.resume) })
	t.Cleanup(resume)
	r.bucket.calls, r.bucket.loss = nil, loss
	answer := make(chan error, 1)
	go func() { answer <- pass() }()
	held := testwait.UntilBeforeAnswer(t, "the pass makes its call of "+method+" on "+prefix, "the pass", answer, func() (*testnats.HeldReplies, bool) {
		select {
		case held := <-loss.held:
			return held, true
		default:
			return nil, false
		}
	})
	testwait.Receive(t, "the hold to withhold the reply of the pass's "+method+" on "+prefix, held.Withheld())
	r.hold.Cut()
	if err := testwait.Receive(t, "the answer of the pass's "+method+" once the drop lost its reply", loss.answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the pass's %s answered %v, want bus.ErrRequestLostWithConnection", method, err)
	}
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	resume()
	return testwait.Receive(t, "the pass's answer", answer)
}

func (r *passLossRig) requireLostPass(t *testing.T, method, prefix string, pass func() error) {
	t.Helper()
	if err := r.lose(t, method, prefix, pass); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the pass whose %s the drop lost answered %v, want the loss (bus.ErrRequestLostWithConnection); its calls: %v", method, err, r.bucket.calls)
	}
}

func (r *passLossRig) requirePass(t *testing.T, what string, pass func() error, want ...bucketCall) {
	t.Helper()
	r.bucket.calls = nil
	if err := pass(); err != nil {
		t.Fatalf("%s answered %v; its calls: %v", what, err, r.bucket.calls)
	}
	at := 0
	for _, call := range r.bucket.calls {
		if call.err != nil && !errors.Is(call.err, nats.ErrKeyNotFound) {
			t.Fatalf("%s: its %s of %s answered %v; its calls: %v", what, call.method, call.key, call.err, r.bucket.calls)
		}
		if at < len(want) && call.method == want[at].method && call.key == want[at].key {
			at++
		}
	}
	if at < len(want) {
		t.Fatalf("%s made %v, want %v among them in that order", what, r.bucket.calls, want)
	}
}

func (r *passLossRig) requireLogged(t *testing.T, what string) {
	t.Helper()
	if line := r.logs.Lines(what); !strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the reader's pass logged no %q naming the loss:\n%s", what, r.logs.String())
	}
}

func (r *passLossRig) requireReadHeldBack(t *testing.T, p PullRequest, what string) {
	t.Helper()
	r.requireLogged(t, what)
	if rec := r.record(t, p); rec.Resolved || rec.NextReadAt != ms(r.now.Add(LadderWait)) {
		t.Fatalf("the record of %+v after the reader's lost call: %+v, want it unresolved with its read held back %s", p, rec, LadderWait)
	}
}

func (r *passLossRig) put(t *testing.T, p PullRequest, change func(*Record)) {
	t.Helper()
	if _, _, err := update(r.bound, p, true, func(rec *Record) error {
		change(rec)
		return nil
	}); err != nil {
		t.Fatalf("write the record of %+v: %v", p, err)
	}
}

func (r *passLossRig) putDecided(t *testing.T) {
	t.Helper()
	r.put(t, testPR, func(rec *Record) {
		rec.Owe("main")
		rec.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: rec.Take(r.now).Seq}, r.now)
		rec.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: rec.Take(r.now).Seq}, r.now.Add(ConfirmWait))
	})
	if rec := r.record(t, testPR); rec.Pending == nil {
		t.Fatalf("the record the row decided holds no pending event: %+v", rec)
	}
}

func (r *passLossRig) record(t *testing.T, p PullRequest) Record {
	t.Helper()
	value, _, err := r.bound.Get(Key(p))
	if err != nil {
		t.Fatalf("read the record of %+v: %v", p, err)
	}
	rec, err := decode(Key(p), value)
	if err != nil {
		t.Fatalf("decode the record of %+v: %v", p, err)
	}
	return rec
}

func (r *passLossRig) requireObserved(t *testing.T, p PullRequest, session string) {
	t.Helper()
	if rec := r.record(t, p); len(rec.Observed) != 1 || rec.Observed[0] != session || !rec.Owed {
		t.Fatalf("the record of %+v after the scan: %+v, want it owing a read for %s alone", p, rec, session)
	}
}

func (r *passLossRig) requireRead(t *testing.T) {
	t.Helper()
	if rec := r.record(t, testPR); rec.Owed || rec.First == nil || rec.Claim != nil {
		t.Fatalf("the record after the reader's pass: %+v, want GitHub's CONFLICTING answer read into it", rec)
	}
}

func (r *passLossRig) requireEventPublished(t *testing.T) {
	t.Helper()
	if r.sent.published != 1 {
		t.Fatalf("the publish pass published %d events, want the one to s1", r.sent.published)
	}
	for _, env := range r.sent.stored {
		if env.Topic != contracts.LegacyAgentSubject("s1") {
			t.Fatalf("the publish pass published %+v, want the event to s1", env)
		}
	}
	if rec := r.record(t, testPR); rec.Pending != nil || len(rec.Queued) != 0 {
		t.Fatalf("the record after the publish: %+v, want its event published and nothing queued", rec)
	}
}

type lossBucket struct {
	Bucket
	hold  *testnats.ReplyHold
	loss  *bucketLoss
	calls []bucketCall
}

type bucketLoss struct {
	method, prefix string
	held           chan *testnats.HeldReplies
	answered       chan error
	resume         chan struct{}
}

type bucketCall struct {
	method, key string
	err         error
}

func (b *lossBucket) call(method, key string, call func() error) {
	loss := b.loss
	losing := loss != nil && loss.method == method
	if losing {
		b.loss = nil
		loss.held <- b.hold.Hold(loss.prefix)
	}
	err := call()
	b.calls = append(b.calls, bucketCall{method: method, key: key, err: err})
	if losing {
		loss.answered <- err
		<-loss.resume
	}
}

func (b *lossBucket) Get(key string) (value []byte, revision uint64, err error) {
	b.call("Get", key, func() error {
		value, revision, err = b.Bucket.Get(key)
		return err
	})
	return value, revision, err
}

func (b *lossBucket) Create(key string, value []byte) (revision uint64, err error) {
	b.call("Create", key, func() error {
		revision, err = b.Bucket.Create(key, value)
		return err
	})
	return revision, err
}

func (b *lossBucket) Update(key string, value []byte, last uint64) (revision uint64, err error) {
	b.call("Update", key, func() error {
		revision, err = b.Bucket.Update(key, value, last)
		return err
	})
	return revision, err
}

func (b *lossBucket) Delete(key string, revision uint64) (err error) {
	b.call("Delete", key, func() error {
		err = b.Bucket.Delete(key, revision)
		return err
	})
	return err
}

func (b *lossBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) (err error) {
	b.call("Scan", filter, func() error {
		err = b.Bucket.Scan(ctx, filter, visit)
		return err
	})
	return err
}
