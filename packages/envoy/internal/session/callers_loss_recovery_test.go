package session

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sessionLossRig struct {
	client *bus.Client
	hold   *testnats.ReplyHold
	ctx    context.Context
}

func newSessionLossRig(t *testing.T) *sessionLossRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	return &sessionLossRig{client: client, hold: hold, ctx: testwait.Context(t)}
}

// lose requires the call to answer before restoring the connection, then waits for the client to
// reconnect before returning. A held acknowledgement proves a write reached the real server.
func (r *sessionLossRig) lose(t *testing.T, subject string, call func() error) error {
	t.Helper()
	held := r.hold.Hold(subject)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "a withheld reply on "+subject, func() (bool, bool) {
		select {
		case <-held.Withheld():
			return true, true
		case err := <-answered:
			t.Fatalf("caller returned before its reply was held: %v", err)
		default:
		}
		return false, false
	})
	r.hold.Cut()
	err := testwait.Receive(t, "the session caller to answer while reconnects are refused", answered)
	r.hold.Restore()
	testwait.Until(t, "the session client to reconnect", func() (string, bool) {
		return r.client.Connection().Status().String(), r.client.Connection().IsConnected()
	})
	return err
}

// The known-session writes answer the loss; the next request reads their landed
// record. Reaper reads and deletes fail only that pass, and its next pass continues. A
// registration's write (RecordRegistrationWithin) whose reply the drop lost reads the bucket's
// leader, which answers while the connection is down that it is reconnecting, so the write answers
// ErrPrincipalUnrecorded over that read's failure, an answer the registration route sends again;
// the write sent again once the connection is back (RecordRegistrationAgainWithin) is refused at
// the admission's revision, reads the leader naming its principal, and answers ErrRecordStands
// beside ErrRecordWrittenSince, leaving the record the lost write landed.
//
// The controls of the registration's write: RecordRegistrationWithin answering the write's failure
// with no read of the leader (readAfterFailedWrite) answers the loss alone, and
// RecordRegistrationAgainWithin with no read of the leader after its refused compare-and-swap
// answers ErrPrincipalUnrecorded.
func TestEverySessionBucketCallLostWithItsConnectionIsRecoveredByItsNextCaller(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"clearPrincipal", "writeWithin create", "writeWithin keep update", "writeWithin admission update", "RecordRegistrationWithin", "touch", "streamState", "applyMaxAge", "deleteGone", "judgeGone", "readLatest"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSessionLossRig(t)
			const sessionID = "ses_caller_loss"
			if name == "RecordRegistrationWithin" {
				loseRegistrationWrite(t, r, sessionID)
				return
			}
			if name == "clearPrincipal" || name == "writeWithin create" || name == "writeWithin keep update" || name == "writeWithin admission update" || name == "touch" {
				known := openKnownOn(t, r.client.Connection(), time.Now)
				known.StopWatch() // Only the caller under test reads or writes this bucket now.
				record := KnownSession{SessionID: sessionID, Topics: []string{"notifications.first"}, Principal: "service-one", PrincipalRecorded: true}
				if name != "writeWithin create" {
					if err := register(t, known, record); err != nil {
						t.Fatal(err)
					}
				}
				record.Topics = []string{"notifications.next"}
				call := func() error { return known.writeWithin(r.ctx, record, false, nil, nil) }
				switch name {
				case "clearPrincipal":
					call = func() error { _, err := known.AdmitRegistration(r.ctx, sessionID, "service-two", nil, nil); return err }
				case "writeWithin admission update":
					admission, err := known.AdmitRegistration(r.ctx, sessionID, record.Principal, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					call = func() error { return known.writeWithin(r.ctx, record, false, &admission, nil) }
				case "touch":
					touchedAt := time.Now().Add(knownSessionTouchAge + time.Minute)
					call = func() error {
						return known.touch(r.ctx, known.watch(), ListedSession{SessionID: sessionID, UpdatedAt: touchedAt.UnixMilli()}, touchedAt)
					}
					if err := r.lose(t, "$KV."+bus.KnownSessionBucket+"."+sessionID, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
						t.Fatalf("touch answered %v, want the loss", err)
					}
					if got, found, err := known.Read(r.ctx, sessionID); err != nil || !found || got.LastSeen != touchedAt.UnixMilli() {
						t.Fatalf("read back the lost touch: %+v, %v, %v; want last_seen %d", got, found, err, touchedAt.UnixMilli())
					}
					if err := call(); err != nil {
						t.Fatalf("next pass's touch of the record the lost one moved: %v", err)
					}
					return
				}
				if err := r.lose(t, "$KV."+bus.KnownSessionBucket+"."+sessionID, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Fatalf("known-session caller answered %v, want the loss", err)
				}
				got, found, err := known.Read(r.ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read back the lost write: %+v, %v, %v", got, found, err)
				}
				if name == "clearPrincipal" {
					if got.PrincipalRecorded || got.Principal != "" {
						t.Fatalf("lost clear left a principal: %+v", got)
					}
					if _, err := known.AdmitRegistration(r.ctx, sessionID, "service-two", nil, nil); err != nil {
						t.Fatalf("next admission: %v", err)
					}
				} else {
					if len(got.Topics) != 1 || got.Topics[0] != "notifications.next" {
						t.Fatalf("lost write did not land: %+v", got)
					}
					record.Topics = []string{"notifications.after"}
					if err := known.RecordWithin(r.ctx, record, nil); err != nil {
						t.Fatalf("next caller's write: %v", err)
					}
				}
				return
			}
			if name == "streamState" {
				reaper := SessionReaper{Client: r.client}
				if err := r.client.Publish(contracts.Envelope{Topic: contracts.AgentSubject(contracts.NoProject, sessionID), Source: "agent", EventID: "caller-loss", DedupeKey: "caller-loss", IssuedAt: time.Now().UnixMilli()}); err != nil {
					t.Fatal(err)
				}
				if state := reaper.streamState(r.ctx); state.LastSeq == 0 {
					t.Fatal("the fixture did not store its message")
				}
				var state natsgo.StreamState
				if err := r.lose(t, "$JS.API.STREAM.INFO."+bus.Stream, func() error { state = reaper.streamState(r.ctx); return nil }); err != nil || state.LastSeq != 0 {
					t.Fatalf("lost stream read = %+v, %v; want zero state", state, err)
				}
				if state := reaper.streamState(r.ctx); state.LastSeq == 0 {
					t.Fatal("the next reaper pass did not read the stored message")
				}
				return
			}
			reg := openBindingRegistry(t, r.client, WithSessionGoneHorizon(time.Second), WithSessionLiveWindow(time.Second))
			reg.StopWatch() // Prevent a periodic probe from taking the held stream reply.
			kv := reg.watcher.KV()
			if name == "applyMaxAge" {
				if err := r.lose(t, "$JS.API.STREAM.INFO.KV_"+bus.SessionBucket, func() error { return reg.applyMaxAge(r.ctx) }); !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Fatalf("age read answered %v, want the loss", err)
				}
				if err := reg.applyMaxAge(r.ctx); err != nil || reg.TTL() != time.Minute {
					t.Fatalf("next age read: TTL %s, error %v", reg.TTL(), err)
				}
				return
			}
			value := []byte(`{"session_id":"` + sessionID + `","machine_id":"test-machine","updated_at":1,"projects":["INFRA"]}`)
			revision, err := kv.Put(sessionID, value)
			if err != nil {
				t.Fatal(err)
			}
			prefix := "$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + ".$KV." + bus.SessionBucket + "." + sessionID
			call := func() error { _, _, err := reg.judgeGone(r.ctx, kv, sessionID); return err }
			switch name {
			case "readLatest":
				call = func() error { _, err := readLatest(r.ctx, kv, sessionID, false); return err }
			case "deleteGone":
				prefix = "$KV." + bus.SessionBucket + "." + sessionID
				call = func() error {
					_, err := reg.deleteGone(r.ctx, goneCandidate{sessionID: sessionID, revision: revision}, nil)
					return err
				}
			}
			if err := r.lose(t, prefix, call); !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("session caller answered %v, want the loss", err)
			}
			if name == "deleteGone" {
				if got, _, err := reg.judgeGone(r.ctx, kv, sessionID); err != nil || got != 0 {
					t.Fatalf("next pass judged revision %d, %v; want the landed delete's absence", got, err)
				}
			} else if err := call(); err != nil {
				t.Fatalf("next caller: %v", err)
			}
		})
	}
}

// loseRegistrationWrite loses the reply of a registration's compare-and-swap of sessionID's record
// with its connection and requires the recovery the registration route makes of it: the write's
// own read of the bucket's leader (RecordRegistrationWithin), and the write the route sends again
// for an answer the loss left unsettled (RecordRegistrationAgainWithin) once the connection is back.
func loseRegistrationWrite(t *testing.T, r *sessionLossRig, sessionID string) {
	known := openKnownOn(t, r.client.Connection(), time.Now)
	known.StopWatch() // Only the caller under test reads or writes this bucket now.
	record := KnownSession{SessionID: sessionID, Topics: []string{"notifications.first"}, Principal: "service-one", PrincipalRecorded: true}
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	admission, err := known.AdmitRegistration(r.ctx, sessionID, record.Principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	record.Topics = []string{"notifications.next"}
	err = r.lose(t, "$KV."+bus.KnownSessionBucket+"."+sessionID, func() error {
		return known.RecordRegistrationWithin(r.ctx, admission, record, nil)
	})
	if !errors.Is(err, ErrPrincipalUnrecorded) || !errors.Is(err, bus.ErrReconnecting) || errors.Is(err, ErrRecordStands) {
		t.Fatalf("the registration's write whose reply the drop lost answered %v; want ErrPrincipalUnrecorded over its leader read's reconnecting answer", err)
	}
	err = known.RecordRegistrationAgainWithin(r.ctx, r.ctx, admission, record, nil)
	if !errors.Is(err, ErrRecordStands) || !errors.Is(err, ErrRecordWrittenSince) || errors.Is(err, ErrPrincipalUnrecorded) {
		t.Fatalf("the registration's write sent again answered %v; want ErrRecordStands beside ErrRecordWrittenSince", err)
	}
	got, found, err := known.Read(r.ctx, sessionID)
	if err != nil || !found || len(got.Topics) != 1 || got.Topics[0] != "notifications.next" || !got.PrincipalRecorded || got.Principal != record.Principal {
		t.Fatalf("the record after the lost write and the write sent again: %+v, %t, %v; want the lost write's topics and its principal recorded", got, found, err)
	}
}

// The fourth STREAM.INFO is Status: EnsureKeyValue first looks up the existing
// bucket, reads its configuration, then opens its jetstream handle. Gate those
// three requests separately so the loss cannot hit an earlier open-time read.
func TestASessionRegistryWhoseInitialStatusLosesItsConnectionUsesItsConfiguredTTL(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, uri)
	t.Cleanup(proxy.Restore)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	subject := "$JS.API.STREAM.INFO.KV_" + bus.SessionBucket
	gate := proxy.Withhold(subject, "")
	type answer struct {
		registry *SessionRegistry
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		reg, err := OpenSessionRegistry(testwait.Context(t), client.Connection(), WithSessionReplicas(1), WithSessionTTL(time.Minute))
		answered <- answer{reg, err}
	}()
	for range 3 {
		testwait.Receive(t, "an open prerequisite's STREAM.INFO", gate.Held())
		next := proxy.Withhold(subject, "")
		gate.Release()
		gate = next
	}
	testwait.Receive(t, "the initial Status request", gate.Held())
	proxy.Cut()
	gate.Release()
	got := testwait.Receive(t, "OpenSessionRegistry to answer before reconnect", answered)
	if got.err != nil || got.registry == nil {
		t.Fatalf("open after the status loss = %v", got.err)
	}
	t.Cleanup(got.registry.StopWatch)
	if ttl := got.registry.TTL(); ttl != time.Minute {
		t.Fatalf("TTL after a lost Status = %s, want the configured minute", ttl)
	}
	proxy.Restore()
	testwait.Until(t, "the session client to reconnect", func() (string, bool) { return client.Connection().Status().String(), client.Connection().IsConnected() })
	if err := got.registry.Rewatch(testwait.Context(t), client.Connection()); err != nil {
		t.Fatalf("next read of the bucket: %v", err)
	}
	testwait.Until(t, "the new read to adopt the bucket's two-minute TTL", func() (time.Duration, bool) {
		ttl := got.registry.TTL()
		return ttl, ttl == 2*time.Minute
	})
}

// A known-session write the bucket's stream did not take reads that stream to tell a deleted bucket
// from any other failure (writeRecord, knownBucketGone). A read whose reply the drop of its
// connection lost answers the loss while the connection is still down, which names no missing
// bucket, so the write answers its own failure, not ErrKnownSessionsUnavailable; once the
// connection is back the next write's read finds the bucket and answers the same. The client's
// clock stands still, so the read's own bound never ends it: a read that did not end at the loss
// never answers, and the row gives up.
func TestAKnownBucketReadLostWithItsConnectionAnswersTheWritesOwnFailure(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond), bus.WithClock(clocktest.New(time.Now())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	// The hold withholds the first read of the bucket's stream the connection sends once it is set,
	// so nothing but the write may read that stream from then on. The store reads it on its own: the
	// sweep's start pass reads it as soon as the cache is ready (collectChunks), and StopWatch ends no
	// pass already begun, so under load that read can reach the hold first, and the write, which has
	// sent nothing yet, then waits for a reconnect the row restores only once the write has answered.
	// So Ready never answers and no start pass runs, the hourly and marker passes tick on a clock
	// nothing moves, the watcher probes nothing, and StopWatch retires the watcher and the sweep.
	notReady := KnownSessionTouches{Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	known := openKnownOn(t, client.Connection(), time.Now, WithKnownSessionTouches(notReady),
		WithKnownSessionTimers(clocktest.New(time.Now())), withKnownSessionWatch(kvwatch.WithStreamProbeInterval(0)))
	known.StopWatch()
	watcher := known.watch()
	kv, epoch := watcher.Handle()
	record := KnownSession{SessionID: "ses_known_bucket_read_loss", Topics: []string{"notifications.first"}}
	buf, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the head's own refusal")
	write := func() error {
		_, err := known.writeRecord(testwait.Context(t), watcher, kv, epoch, record.SessionID, record, buf, nil, kvchunk.Layout{},
			func(context.Context, bus.KeyValue, []byte) (uint64, error) { return 0, refused }, nil)
		return err
	}
	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket)
	answered := make(chan error, 1)
	go func() { answered <- write() }()
	testwait.Receive(t, "the hold to withhold the bucket's stream read", held.Withheld())
	hold.Cut()
	err = testwait.Receive(t, "the write whose stream read the drop lost", answered)
	if client.Connection().IsConnected() {
		t.Fatalf("the write answered %v only once the client was connected again, want it answered while the connection was down", err)
	}
	if !errors.Is(err, refused) || errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Fatalf("the write whose stream read the drop lost answered %v, want its own failure and not ErrKnownSessionsUnavailable", err)
	}
	hold.Restore()
	testwait.Until(t, "the session client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().IsConnected()
	})
	if err := write(); !errors.Is(err, refused) || errors.Is(err, ErrKnownSessionsUnavailable) {
		t.Fatalf("the write once the connection was back answered %v, want its own failure", err)
	}
}
