//go:build natslive

package fanouttest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type bucketWrite func() (*jetstream.PubAck, error)

type bucketWrites struct {
	jetstream.JetStream
	mu   sync.Mutex
	seen map[string]int
	on   func(key string, n int, send bucketWrite) (*jetstream.PubAck, error)
}

func (b *bucketWrites) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	key := strings.TrimPrefix(msg.Subject, "$KV."+native.FanoutBucket+".")
	b.mu.Lock()
	b.seen[key]++
	n := b.seen[key]
	b.mu.Unlock()
	return b.on(key, n, func() (*jetstream.PubAck, error) {
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		return b.JetStream.PublishMsg(ctx, msg, opts...)
	})
}

func (b *bucketWrites) count(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seen[key]
}

type oneSlice struct {
	*sliceRun
	t      *testing.T
	writes *bucketWrites
	other  *state.State
	kv     bus.KeyValue
}

const (
	heldKey  = "behind.0.held"
	otherKey = "behind.0.other"
	rowKey   = "newest.0.session"
	placeKey = "place.0"
	ownerKey = "owner.0"
)

func startSlice(t *testing.T, on func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error)) *oneSlice {
	t.Helper()
	_, url := testnats.Start(t)
	ctx := testnats.Context(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket := FanoutBucket("fanout")
	bucket.Replicas = 1
	if _, err := js.AddStream(&bucket); err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, js, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	s := &oneSlice{t: t, other: state.New(kv), kv: kv, writes: &bucketWrites{JetStream: kv.Streams(), seen: map[string]int{}}}
	s.writes.on = func(_ string, _ int, send bucketWrite) (*jetstream.PubAck, error) { return send() }
	states := state.New(bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), s.writes))
	owner, answer, err := states.TakeOwner(ctx, 0, "own", 0)
	if err != nil || answer.Outcome != state.Stored {
		t.Fatalf("take the slice: %+v, %v", answer, err)
	}
	s.writes.seen = map[string]int{}
	s.writes.on = func(key string, n int, send bucketWrite) (*jetstream.PubAck, error) { return on(s, key, n, send) }
	s.sliceRun = &sliceRun{
		cfg: ReplicaConfig{Process: "own", LogFirst: 1}, states: states, owner: owner, logID: "log", mailboxID: "mailbox",
		times: &logTimes{started: time.Now().UnixNano()}, result: SliceRun{Dropped: map[string]int64{}},
	}
	s.ctx, s.cancel = context.WithCancelCause(ctx)
	t.Cleanup(func() { s.cancel(nil) })
	s.front = newFrontier(time.Now(), 1, 1000, nil)
	s.rows = &rowWriter{slice: s.sliceRun, sessions: map[string]*rowSession{}}
	s.lines = newLines(s.sliceRun, &keptCopies{bound: KeptBytes, stop: func(error) {}})
	return s
}

func (s *oneSlice) take(process string) {
	s.t.Helper()
	now, err := s.other.ReadOwner(context.Background(), 0)
	if err != nil {
		s.t.Errorf("read the owner's key: %v", err)
		return
	}
	if _, answer, err := s.other.TakeOwner(context.Background(), 0, process, now.Revision); err != nil || answer.Outcome != state.Stored {
		s.t.Errorf("%s takes the slice: %+v, %v", process, answer, err)
	}
}

func (s *oneSlice) otherRow(revision uint64) state.Answer {
	s.t.Helper()
	answer, err := s.other.WriteRow(context.Background(), 0, "session", native.FanoutRow{LogID: "other"}, revision)
	if err != nil {
		s.t.Errorf("the other process's row: %v", err)
	}
	return answer
}

func (s *oneSlice) stands(key string) bool {
	s.t.Helper()
	entry, err := s.kv.ReadFromLeader(context.Background(), key)
	if err != nil {
		s.t.Fatalf("read %s: %v", key, err)
	}
	return entry.Kind == bus.LeaderPut
}

func (s *oneSlice) write(what string) error {
	switch what {
	case "row":
		return s.rows.write("session", 1, &rowSession{row: native.FanoutRow{LogID: "own"}})
	case "mark":
		return s.mark("held")
	case "end":
		return s.storeMark("held", "end", func(ctx context.Context) (state.Answer, error) { return s.states.EndBehind(ctx, 0, "held", s.owner) })
	}
	panic(what)
}

func (s *oneSlice) mark(session string) error {
	mark := native.FanoutBehind{
		LogID: "log", LogSeq: 7, List: []byte(`{}`), ListLogSeq: 2, ListLogID: "log",
		ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}
	return s.storeMark(session, "mark", func(ctx context.Context) (state.Answer, error) {
		return s.states.WriteBehind(ctx, 0, session, mark, s.owner)
	})
}

func (s *oneSlice) placing() (stop func()) {
	ended := make(chan struct{})
	go func() { defer close(ended); _, _ = s.place() }()
	stop = func() { s.front.stop(); <-ended }
	s.t.Cleanup(stop)
	return stop
}

func (s *oneSlice) awaitPlace(seq uint64) {
	s.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if place, _, err := s.other.ReadPlace(context.Background(), 0); err == nil && place.LogSeq == seq {
			return
		} else if s.ctx.Err() != nil || time.Now().After(end) {
			s.t.Fatalf("the slice's place is %d (%v), want %d; the slice ended with %v", place.LogSeq, err, seq, context.Cause(s.ctx))
		}
	}
}

func keyOf(what string) string {
	return map[string]string{"row": rowKey, "mark": heldKey, "end": heldKey, "place": placeKey}[what]
}

func TestAWriteIsSentAgainForAsLongAsNoServerAnswers(t *testing.T) {
	const silent = 22
	for _, what := range []string{"row", "mark", "end"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			s := startSlice(t, func(_ *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
				if key == keyOf(what) && n <= silent {
					return nil, jetstream.ErrNoStreamResponse
				}
				return send()
			})
			began := time.Now()
			if err := s.write(what); err != nil {
				t.Fatalf("a %s that no server answered %d times: %v", what, silent, err)
			}
			if s.writes.count(keyOf(what)) != silent+1 || time.Since(began) < 4*time.Second {
				t.Fatalf("%d writes in %s, want %d with pauses that grow to 250 ms", s.writes.count(keyOf(what)), time.Since(began), silent+1)
			}
		})
	}
}

func TestTheTwentiethRefusalOfARowStillEndsTheSlice(t *testing.T) {
	s := startSlice(t, func(s *oneSlice, key string, _ int, send bucketWrite) (*jetstream.PubAck, error) {
		row, revision, err := s.other.ReadRow(context.Background(), 0, "session")
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return nil, err
		}
		if _, err := s.other.WriteRow(context.Background(), 0, "session", native.FanoutRow{LogID: row.LogID + "x"}, revision); err != nil {
			return nil, err
		}
		return send()
	})
	if err := s.write("row"); err == nil || s.writes.count(rowKey) != 20 {
		t.Fatalf("a row that is refused each time: %v after %d writes, want an error after 20", err, s.writes.count(rowKey))
	}
}

func TestAnOldOwnerWritesNoRowOverTheNewOwners(t *testing.T) {
	for _, c := range []struct {
		name string
		on   func(s *oneSlice, n int, send bucketWrite) (*jetstream.PubAck, error)
		row  string
		lost bool
	}{
		{"lost in a wait, before the look", func(s *oneSlice, n int, send bucketWrite) (*jetstream.PubAck, error) {
			if n == 1 {
				s.take("other")
				return nil, nats.ErrNoResponders
			}
			return send()
		}, "", true},
		{"lost before a refusal, and so before the look", func(s *oneSlice, n int, send bucketWrite) (*jetstream.PubAck, error) {
			if n == 1 {
				s.take("other")
				s.otherRow(0)
			}
			return send()
		}, "other", true},
		{"lost after the look, with the new owner's row written", func(s *oneSlice, n int, send bucketWrite) (*jetstream.PubAck, error) {
			switch n {
			case 1:
				return nil, nats.ErrNoResponders
			case 2:
				s.take("other")
				s.otherRow(0)
			}
			return send()
		}, "other", true},
		{"lost after the look, before the new owner's row", func(s *oneSlice, n int, send bucketWrite) (*jetstream.PubAck, error) {
			switch n {
			case 1:
				return nil, nats.ErrNoResponders
			case 2:
				s.take("other")
			}
			return send()
		}, "own", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startSlice(t, func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
				return c.on(s, n, send)
			})
			if err := s.write("row"); (err != nil) != c.lost {
				t.Errorf("the old owner's write ended with %v, want an error: %v", err, c.lost)
			}
			row, revision, err := s.other.ReadRow(context.Background(), 0, "session")
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatal(err)
			}
			if row.LogID != c.row {
				t.Fatalf("the row that stands is %q's, want %q's", row.LogID, c.row)
			}
			if c.row != "own" {
				return
			}
			if answer := s.otherRow(0); answer.Outcome != state.Refused {
				t.Fatalf("the new owner's write that does not know the late row: %+v, want it refused", answer)
			}
			if answer := s.otherRow(revision); answer.Outcome != state.Stored {
				t.Fatalf("the new owner's write after it read the row again: %+v, want it stored", answer)
			}
		})
	}
}

func TestASliceGoesOnAfterItsOwnNewClaim(t *testing.T) {
	for _, what := range []string{"mark", "end", "place"} {
		t.Run(what, func(t *testing.T) {
			s := startSlice(t, func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
				if key == keyOf(what) && n == 1 {
					s.take("own")
				}
				return send()
			})
			if what == "place" {
				s.front.add(0, 0, 1)
				s.placing()
				s.awaitPlace(1)
				return
			}
			if err := s.write(what); err != nil {
				t.Fatalf("a %s that the slice's own newer claim refuses once: %v", what, err)
			}
			if s.stands(heldKey) != (what == "mark") {
				t.Fatalf("the mark after the %s stands: %v", what, s.stands(heldKey))
			}
		})
	}
}

func TestALateWriteCannotUndoANewerOne(t *testing.T) {
	for _, what := range []string{"end", "place"} {
		t.Run(what, func(t *testing.T) {
			var late bucketWrite
			first := map[string]int{"end": 2, "place": 1}[what]
			s := startSlice(t, func(_ *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
				if key == keyOf(what) && n == first {
					late = send
					return nil, nats.ErrTimeout
				}
				return send()
			})
			if what == "end" {
				for _, write := range []string{"mark", "end", "mark"} {
					if err := s.write(write); err != nil {
						t.Fatalf("the %s: %v", write, err)
					}
				}
			} else {
				s.front.add(0, 0, 1)
				s.placing()
				s.awaitPlace(1)
				s.front.add(0, 0, 2)
				s.awaitPlace(2)
			}
			if _, err := late(); err == nil {
				t.Errorf("the %s of long ago is stored over the newer write", what)
			}
			if what == "end" && !s.stands(heldKey) {
				t.Fatal("the newer mark is gone")
			}
			if what == "place" {
				s.awaitPlace(2)
			}
		})
	}
}

func TestALostAnswerOfTheOwnersKeyDoesNotEndTheSlice(t *testing.T) {
	s := startSlice(t, func(_ *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
		switch {
		case key == heldKey && n == 1:
			return nil, nats.ErrTimeout
		case key == ownerKey && n == 1:
			if _, err := send(); err != nil {
				return nil, err
			}
			return nil, nats.ErrTimeout
		}
		return send()
	})
	if err := s.write("mark"); err != nil || !s.stands(heldKey) {
		t.Fatalf("a mark whose claim was renewed without an answer: %v, stands: %v", err, s.stands(heldKey))
	}
	if s.writes.count(ownerKey) == 0 {
		t.Fatal("the slice wrote its mark again without a new claim")
	}
	now, err := s.other.ReadOwner(context.Background(), 0)
	if err != nil || now != s.owner {
		t.Fatalf("the slice holds the claim %+v, and the leader %+v, %v", s.owner, now, err)
	}
}

func TestAPlaceAndAnotherMarkStandBesideAMarkWithoutAnAnswer(t *testing.T) {
	others := make(chan error, 1)
	s := startSlice(t, func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
		if key != heldKey || n != 1 {
			return send()
		}
		if _, err := send(); err != nil {
			return nil, err
		}
		s.front.add(0, 0, 1)
		s.placing()
		go func() { others <- s.mark("other") }()
		return nil, nats.ErrTimeout
	})
	if err := s.write("mark"); err != nil {
		t.Fatalf("the mark without an answer: %v", err)
	}
	if err := <-others; err != nil {
		t.Fatalf("the other session's mark: %v", err)
	}
	s.awaitPlace(1)
	if !s.stands(heldKey) || !s.stands(otherKey) || s.ctx.Err() != nil {
		t.Fatalf("the marks stand: %v and %v, and the slice ended with %v", s.stands(heldKey), s.stands(otherKey), context.Cause(s.ctx))
	}
}

func TestASliceWritesNoMarkAndNoPlaceOnceItsClaimIsLost(t *testing.T) {
	for _, what := range []string{"mark", "place"} {
		t.Run(what, func(t *testing.T) {
			s := startSlice(t, func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
				if key == keyOf(what) && n == 1 {
					s.take("other")
					return nil, nats.ErrNoResponders
				}
				return send()
			})
			if what == "mark" {
				if err := s.write(what); err == nil {
					t.Error("a mark whose claim was lost in its wait was written")
				}
			} else {
				s.front.add(0, 0, 1)
				stop := s.placing()
				select {
				case <-s.ctx.Done():
				case <-time.After(10 * time.Second):
					t.Error("the slice goes on without its claim")
				}
				stop()
			}
			if n := s.writes.count(keyOf(what)); n != 1 || s.stands(keyOf(what)) {
				t.Fatalf("%d writes of the %s, which stands: %v; want none after the lost claim", n, what, s.stands(keyOf(what)))
			}
		})
	}
}

func TestASliceWhoseLastPlaceIsNotStoredIsNotDone(t *testing.T) {
	full := &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}
	for name, refused := range map[string]bool{"the last place is stored": false, "the last place is refused": true} {
		t.Run(name, func(t *testing.T) {
			s := startSlice(t, func(_ *oneSlice, key string, _ int, send bucketWrite) (*jetstream.PubAck, error) {
				if refused && key == placeKey {
					return nil, full
				}
				return send()
			})
			s.reader, s.route = &logread.Reader{}, &route.State{}
			s.front = newFrontier(time.Now(), 1, 1, nil)
			s.front.add(0, 0, 1)
			s.run(s.ctx)
			if s.result.Done == refused || (s.result.Err != "") != refused || s.stands(placeKey) == refused {
				t.Fatalf("done %v with the error %q, and the place stands: %v; want done and no error only where the last place stands", s.result.Done, s.result.Err, s.stands(placeKey))
			}
		})
	}
}

func TestASliceIsJudgedByThePlaceThatItStored(t *testing.T) {
	s := startSlice(t, func(s *oneSlice, key string, n int, send bucketWrite) (*jetstream.PubAck, error) {
		if key == placeKey && n == 1 {
			s.front.settle(2, 0)
		}
		return send()
	})
	s.reader, s.route = &logread.Reader{}, &route.State{}
	s.front = newFrontier(time.Now(), 1, 2, nil)
	s.front.add(0, 0, 1)
	s.front.add(1, 0, 2)
	ended, end := context.WithCancel(s.ctx)
	end()
	s.run(ended)
	if passed, _ := s.front.at(); passed != 2 || s.result.Done {
		t.Fatalf("passed %d, done %v; want a slice that passes its end during the write of its last place not done", passed, s.result.Done)
	}
}

type silentOnce struct {
	jetstream.JetStream
	asked map[string]int
}

func (s *silentOnce) silent(call string) bool {
	s.asked[call]++
	return s.asked[call] == 1
}

func (s *silentOnce) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if s.silent("STREAM.INFO") {
		return nil, jetstream.ErrNoStreamResponse
	}
	return s.JetStream.Stream(ctx, name)
}

func (s *silentOnce) CreateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if s.silent("CONSUMER.CREATE") {
		return nil, jetstream.ErrNoStreamResponse
	}
	return s.JetStream.CreateConsumer(ctx, stream, cfg)
}

type silentBucketOnce struct {
	nats.JetStreamContext
	asked int
}

func (s *silentBucketOnce) KeyValue(bucket string) (nats.KeyValue, error) {
	if s.asked++; s.asked == 1 {
		return nil, nats.ErrTimeout
	}
	return s.JetStreamContext.KeyValue(bucket)
}

func TestAReplicaTakesASliceAndOpensItsLogOnceTheServersAnswer(t *testing.T) {
	_, url := testnats.Start(t)
	ctx := testnats.Context(t)
	conn := testnats.Connect(t, url)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket := FanoutBucket("fanout")
	bucket.Replicas = 1
	log := nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Metadata: map[string]string{bus.StreamIDMetadataKey: "log"}}
	for _, stream := range []*nats.StreamConfig{&bucket, &log} {
		if _, err := legacy.AddStream(stream); err != nil {
			t.Fatal(err)
		}
	}
	silent := &silentBucketOnce{JetStreamContext: legacy}
	kv, err := openBucket(ctx, conn, silent)
	if err != nil || silent.asked != 2 {
		t.Fatalf("the bucket does not open after one request without an answer: %v, asked %d times", err, silent.asked)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openStream(ctx, &silentOnce{JetStream: js, asked: map[string]int{}}, bus.Stream); err != nil {
		t.Fatalf("the log does not open after one request without an answer: %v", err)
	}
	writes := &bucketWrites{JetStream: kv.Streams(), seen: map[string]int{}, on: func(_ string, n int, send bucketWrite) (*jetstream.PubAck, error) {
		if n == 1 {
			return nil, jetstream.ErrNoStreamResponse
		}
		return send()
	}}
	reads := &silentOnce{JetStream: js, asked: map[string]int{}}
	states := state.New(bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), writes))
	owner, reader, err := beginSlice(ctx, states, reads, ReplicaConfig{Process: "own", LogFirst: 1}, 0)
	if err != nil {
		t.Fatalf("the slice does not begin after one request without an answer: %v", err)
	}
	defer func() { _ = reader.Close() }()
	if stands, err := states.ReadOwner(ctx, 0); err != nil || stands != owner || owner.Process != "own" {
		t.Fatalf("took the slice as %+v, %v; its key names %+v", owner, err, stands)
	}
	if writes.count(ownerKey) != 2 || reads.asked["STREAM.INFO"] < 2 || reads.asked["CONSUMER.CREATE"] != 2 {
		t.Fatalf("%d claims and the requests %v; want each request that got no answer sent once more", writes.count(ownerKey), reads.asked)
	}
	if _, _, err := beginSlice(ctx, states, reads, ReplicaConfig{Process: "another", LogFirst: 1}, 0); !errors.Is(err, errRefused) || writes.count(ownerKey) != 3 {
		t.Fatalf("another process takes the slice too: %v after %d claims, want one more that is refused", err, writes.count(ownerKey))
	}
}

type silentMail struct {
	jetstream.JetStream
	once sync.Once
	lose func()
}

func (m *silentMail) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	silent := false
	m.once.Do(func() { silent = true; m.lose() })
	if silent {
		return nil, jetstream.ErrNoStreamResponse
	}
	return m.JetStream.PublishMsg(ctx, msg, opts...)
}

func TestACopyIsNotWrittenOnceItsSlicesClaimIsLostInAWait(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	const session = "held"
	slice, topic := topology.FanoutSliceOf(session), "notifications.agent."+session
	var records []ReplayRecord
	records = append(records, ReplayRecord{List: &ReplayList{Time: stageDay, Session: session, Kind: ListKind, Topics: []string{topic}}},
		ReplayRecord{Message: &ReplayMessage{Seq: 100, Time: at(1), Subject: topic, Source: "agent", DataBytes: 600, To: []int32{0}}})
	w := readWindow(t, replayOf(t, []string{session}, records...), Arrangement{Name: "test", Span: time.Hour, Sets: 1})
	conn := testnats.Connect(t, cluster.URL())
	border := time.Now()
	loaded, err := Load(ctx, conn, w, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	mail := &silentMail{lose: func() {
		other := state.New(kv)
		now, err := other.ReadOwner(ctx, slice)
		if err == nil {
			_, _, err = other.TakeOwner(ctx, slice, "other", now.Revision)
		}
		if err != nil {
			t.Errorf("another process takes the slice: %v", err)
		}
	}}
	run, err := RunReplica(ctx, ReplicaConfig{
		URLs: cluster.URLs(), Process: "own", LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq, InstructionsFrom: border, GiveUp: 20 * time.Second,
		mail: func(js jetstream.JetStream) jetstream.JetStream { mail.JetStream = js; return mail },
	})
	if err != nil {
		t.Fatalf("RunReplica: %v", err)
	}
	stored, err := ReadCopies(ctx, cluster.URLs(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 0 || run.Slices[slice].Done || run.Slices[slice].Err == "" {
		t.Fatalf("%d copies are stored after the slice was lost, done %v, error %q; want none, and the slice ended", len(stored), run.Slices[slice].Done, run.Slices[slice].Err)
	}
}
