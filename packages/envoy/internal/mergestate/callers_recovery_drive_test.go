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

// A pass over the merge-state bucket whose bucket call the drop of its connection lost answers the
// loss, and its next pass, which its loop starts whatever the last one answered, recovers from what
// the lost call left: the listener's scan and publish passes (Listener.Scan and
// Listener.PublishPending, each a tick of Listener.Run) return the loss, which Run logs, and
// Dispatch's reader (Reader.Pass) logs it and holds the record's read back. Each row runs the pass
// over a bucket through a hold (mergeLossRig), loses the reply of one call of it with its
// connection, and then makes the next pass as the loop makes it:
//
//   - a create (KV.Create): the scan's record of a subscriber with none (scanOne), and the reader's
//     record of a topic's canonical pull request; the next pass reads the record the lost create
//     landed and goes on from it;
//   - a read (KV.Get): the scan's, the publish pass's and the reader's claim's; the next pass reads
//     again;
//   - a compare-and-swap (KV.Update): the scan's, the publish pass's and the reader's claim's; the
//     next pass reads the record the lost write landed and goes on from it;
//   - a merged record's purge (KV.Delete), the scan's prune: the next scan finds the key gone;
//   - the read of the bucket's stream that begins a pass's scan of its records (kvwatch's
//     drainScan, under KV.Scan): the scan, publish and reader's passes each end at it, and the next
//     pass scans again.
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
			r.requireLostPass(t, "Create", 1, write, r.listener.Scan)
			r.requirePass(t, "the scan after the lost create", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Create in the reader's record of a canonical pull request", func(t *testing.T, r *passLossRig) {
			r.put(t, topic, func(rec *Record) {
				rec.Owe("")
				rec.InterestUntil = ms(r.now.Add(24 * time.Hour))
			})
			r.lose(t, "Create", 1, write, r.readerPass)
			r.requireReadHeldBack(t, topic, "merge state repository resolution failed")
			r.now = r.now.Add(LadderWait)
			r.requirePass(t, "the reader's pass once the read held back is due", r.readerPass, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			if rec := r.record(t, topic); !rec.Resolved {
				t.Fatalf("the topic's record after the pass that read its canonical record again: %+v, want it resolved", rec)
			}
		}},
		{"KV.Get in the scan", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.requireLostPass(t, "Get", 1, read, r.listener.Scan)
			r.requirePass(t, "the scan after the lost read", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Get in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Get", 1, read, r.publishPass)
			if published := r.published(); len(published) != 0 {
				t.Fatalf("the publish pass whose read was lost published %v", published)
			}
			r.requirePass(t, "the publish pass after the lost read", r.publishPass, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"KV.Get in the reader's claim", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Get", 1, read, r.readerPass)
			r.requireLogged(t, "merge state read failed")
			r.requirePass(t, "the reader's pass after the lost read", r.readerPass, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireRead(t)
		}},
		{"KV.Update in the scan", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.requireLostPass(t, "Update", 1, write, r.listener.Scan)
			r.requirePass(t, "the scan after the lost update", r.listener.Scan, bucketCall{"Get", key, nil}, bucketCall{"Update", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"KV.Update in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Update", 1, write, r.publishPass)
			if published := r.published(); len(published) != 0 {
				t.Fatalf("the publish pass whose update was lost published %v", published)
			}
			r.requirePass(t, "the publish pass after the lost update", r.publishPass, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"KV.Update in the reader's claim", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Update", 1, write, r.readerPass)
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
			r.requireLostPass(t, "Delete", 1, purge, r.listener.Scan)
			r.requirePass(t, "the scan after the lost purge", r.listener.Scan)
			if _, _, err := r.bound.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("the record's read after the scan that followed the lost purge answered %v, want nats.ErrKeyNotFound", err)
			}
		}},
		{"KV.Delete in the scan's prune, a purge the server never received", func(t *testing.T, r *passLossRig) {
			// The rig's hold withholds a reply, so the purge it loses has landed. This row's
			// client goes through a proxy that holds the purge back from the server instead, so
			// the purge the drop cuts off never lands, and the next scan sends it again.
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
			r.requireLostPass(t, "Scan", 1, streamRead, r.listener.Scan)
			r.requirePass(t, "the scan after the lost read of the stream", r.listener.Scan, bucketCall{"Scan", AllKeys, nil}, bucketCall{"Create", key, nil})
			r.requireObserved(t, testPR, "s1")
		}},
		{"drainScan's read in the publish pass", func(t *testing.T, r *passLossRig) {
			r.putDecided(t)
			r.requireLostPass(t, "Scan", 1, streamRead, r.publishPass)
			if published := r.published(); len(published) != 0 {
				t.Fatalf("the publish pass whose read of the stream was lost published %v", published)
			}
			r.requirePass(t, "the publish pass after the lost read of the stream", r.publishPass, bucketCall{"Scan", AllKeys, nil}, bucketCall{"Get", key, nil})
			r.requireEventPublished(t)
		}},
		{"drainScan's read in the reader's pass", func(t *testing.T, r *passLossRig) {
			r.put(t, testPR, func(rec *Record) { rec.Owe("main") })
			r.lose(t, "Scan", 1, streamRead, r.readerPass)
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

// passLossRig is a listener's half and Dispatch's reader over the merge-state bucket of a
// mergeLossRig, each through lossBucket, with testPR's one subscriber s1 and a GitHub that answers
// every pull request CONFLICTING.
type passLossRig struct {
	*mergeLossRig
	bucket   *lossBucket
	listener *Listener
	reader   *Reader
	sent     *sentEnvelopes
	logs     *logtest.Buffer
	now      time.Time
	wait     context.Context
}

func newPassLossRig(t *testing.T) *passLossRig {
	t.Helper()
	r := &passLossRig{mergeLossRig: newMergeLossRig(t), sent: &sentEnvelopes{}, logs: &logtest.Buffer{}, now: time.Now(), wait: testwait.Context(t)}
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

// lose runs pass, whose nth call of method loses its reply on prefix with its connection: the hold
// withholds that reply and is cut once it has, and the call must answer the loss
// (bus.ErrRequestLostWithConnection) while the hold refuses every reconnect. The pass's next call
// waits until the hold is restored and the client has reconnected. lose answers the pass's answer.
func (r *passLossRig) lose(t *testing.T, method string, nth int, prefix string, pass func() error) error {
	t.Helper()
	loss := &bucketLoss{method: method, nth: nth, prefix: prefix,
		held: make(chan *testnats.HeldReplies, 1), answered: make(chan error, 1), resume: make(chan struct{})}
	var resumed sync.Once
	resume := func() { resumed.Do(func() { close(loss.resume) }) }
	t.Cleanup(resume)
	r.bucket.calls, r.bucket.loss = nil, loss
	answer := make(chan error, 1)
	go func() { answer <- pass() }()
	held := testwait.Until(t, "the pass to make its call of "+method+" on "+prefix, func() (*testnats.HeldReplies, bool) {
		select {
		case held := <-loss.held:
			return held, true
		case err := <-answer:
			t.Fatalf("the pass answered %v before its call of %s; its calls: %v", err, method, r.bucket.calls)
		default:
		}
		return nil, false
	})
	testwait.Receive(t, "the hold to withhold the reply of the pass's "+method+" on "+prefix, held.Withheld())
	r.hold.Cut()
	requireLost(t, "the pass's "+method, testwait.Receive(t, "the answer of the pass's "+method+" once the drop lost its reply", loss.answered))
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	resume()
	err := testwait.Receive(t, "the pass's answer", answer)
	r.bucket.loss = nil
	return err
}

// requireLostPass is lose for a pass that answers what it could not do, Listener.Scan's and
// Listener.PublishPending's: the pass must answer the loss, which Listener.Run logs before its next
// tick.
func (r *passLossRig) requireLostPass(t *testing.T, method string, nth int, prefix string, pass func() error) {
	t.Helper()
	if err := r.lose(t, method, nth, prefix, pass); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the pass whose %s the drop lost answered %v, want the loss (bus.ErrRequestLostWithConnection); its calls: %v", method, err, r.bucket.calls)
	}
}

// requirePass runs pass, as its loop runs the next one, and requires it to answer nil with each
// of its bucket calls answered (a key a read finds missing aside), among them the calls want names,
// in that order.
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

// requireLogged requires the reader's pass to have answered its loss with the line what, naming the
// loss.
func (r *passLossRig) requireLogged(t *testing.T, what string) {
	t.Helper()
	if line := r.logs.Lines(what); !strings.Contains(line, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the reader's pass logged no %q naming the loss:\n%s", what, r.logs.String())
	}
}

// requireReadHeldBack requires the reader's pass to have logged what, naming the loss, and to have
// held p's next read back LadderWait.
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

// putDecided writes testPR's record with a conflict decided and waiting for its publish.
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
	if published := r.published(); len(published) != 1 || published[0] != contracts.LegacyAgentSubject("s1") {
		t.Fatalf("the publish pass published %v, want the event to s1 once", published)
	}
	if rec := r.record(t, testPR); rec.Pending != nil || len(rec.Queued) != 0 {
		t.Fatalf("the record after the publish: %+v, want its event published and nothing queued", rec)
	}
}

func (r *passLossRig) published() []string {
	r.sent.mu.Lock()
	defer r.sent.mu.Unlock()
	return append([]string(nil), r.sent.topics...)
}

// sentEnvelopes is the publisher of the rig's listener: it stores the topic of each envelope.
type sentEnvelopes struct {
	mu     sync.Mutex
	topics []string
}

func (s *sentEnvelopes) Publish(env contracts.Envelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.topics = append(s.topics, env.Topic)
	return nil
}

// lossBucket is the bucket a rig's pass runs over: it records each call and its answer, and holds
// the reply of the call a bucketLoss names.
type lossBucket struct {
	Bucket
	hold  *testnats.ReplyHold
	loss  *bucketLoss
	calls []bucketCall
}

// bucketLoss names the call of a pass whose reply the hold withholds: the nth call of method, held
// on prefix. held carries the hold as the call starts and answered the call's answer; the pass's
// next call waits for resume.
type bucketLoss struct {
	method, prefix string
	nth, seen      int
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
	losing := false
	if loss != nil && loss.method == method {
		loss.seen++
		if losing = loss.seen == loss.nth; losing {
			loss.held <- b.hold.Hold(loss.prefix)
		}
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
