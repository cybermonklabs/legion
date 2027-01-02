package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	guardStreamInfo = "STREAM.INFO"
	guardMessageGet = "STREAM.MSG.GET"
)

const guardNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

func withSessionGuardRequests(requests guardRequests) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.guard = requests }
}

func withKnownSessionGuardRequests(requests guardRequests) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.guard = requests }
}

type guardFixture struct {
	stream, subject string
	conn            *natsgo.Conn

	mu      sync.Mutex
	answers map[string][]string
}

func unreadableSubject(t *testing.T, conn *natsgo.Conn, bucket, key string) *guardFixture {
	t.Helper()
	stream, subject := "KV_"+bucket, "$KV."+bucket+"."+key
	return &guardFixture{stream: stream, subject: subject, conn: conn, answers: map[string][]string{
		guardStreamInfo: {guardLeaderInfo(t, stream, subject)},
		guardMessageGet: {guardNoMessage},
	}}
}

func (f *guardFixture) unlistedOnce(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[guardStreamInfo] = append([]string{guardLeaderInfo(t, f.stream)}, f.answers[guardStreamInfo]...)
}

func (f *guardFixture) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind string
	switch {
	case subject == "$JS.API."+guardStreamInfo+"."+f.stream && request.SubjectsFilter == f.subject:
		kind = guardStreamInfo
	case subject == "$JS.API."+guardMessageGet+"."+f.stream && request.LastBySubject == f.subject:
		kind = guardMessageGet
	default:
		return f.conn.RequestWithContext(ctx, subject, data)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	answers := f.answers[kind]
	if len(answers) == 0 {
		return nil, fmt.Errorf("the fixture holds no answer to %s", subject)
	}
	if len(answers) > 1 {
		f.answers[kind] = answers[1:]
	}
	return &natsgo.Msg{Subject: subject, Data: []byte(answers[0])}, nil
}

func guardLeaderInfo(t *testing.T, stream string, listed ...string) string {
	t.Helper()
	subjects := map[string]uint64{}
	for _, subject := range listed {
		subjects[subject] = 1
	}
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   1,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state": map[string]any{
			"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
			"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
			"subjects": subjects,
		},
		"cluster": map[string]any{
			"name":         "hub",
			"leader":       "hub-1",
			"leader_since": "2026-12-24T00:00:01Z",
			"replicas":     []map[string]any{peer("hub-0"), peer("hub-2")},
		},
		"ts": "2026-12-24T00:00:06Z",
	})
	if err != nil {
		t.Fatalf("encode the leader's filtered stream info: %v", err)
	}
	return string(answer)
}

func guardSeries(t *testing.T, registry *metrics.Registry, stream, writer string) int64 {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count
		}
	}
	t.Fatalf("no series %s{stream=%q,writer=%q} is exported", name, stream, writer)
	return 0
}

func openGuardedRegistry(t *testing.T, fixture *guardFixture, registry *metrics.Registry) *SessionRegistry {
	t.Helper()
	reg, err := OpenSessionRegistry(t.Context(), fixture.conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second),
		WithSessionUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)), withSessionGuardRequests(fixture))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	return reg
}

func openGuardedKnown(t *testing.T, fixture *guardFixture, registry *metrics.Registry) *KnownSessions {
	t.Helper()
	return openKnownOn(t, fixture.conn, time.Now, WithKnownSessionUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)), withKnownSessionGuardRequests(fixture))
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	sessionStream, knownStream := "KV_"+bus.SessionBucket, "KV_"+bus.KnownSessionBucket
	t.Run("A5", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_guarded_registration"
		registry := metrics.New()
		reg := openGuardedRegistry(t, unreadableSubject(t, setupNATS(t).Conn, bus.SessionBucket, sessionID), registry)
		if count := guardSeries(t, registry, sessionStream, "session_registration"); count != 0 {
			t.Fatalf("before any write the series of the session registration's writer reads %d, want 0", count)
		}

		ctx := testwait.Context(t)
		_, err := reg.PutWithin(ctx, sessionID, SessionEntry{MachineID: "example-host", Projects: []string{}}, nil)
		if !errors.Is(err, bus.ErrUnreadableSubject) || bus.IsCASConflict(err) {
			t.Fatalf("a registration over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject and no conflict", err)
		}
		kv, _ := reg.watcher.Handle()
		newest, err := kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's newest entry: %v", sessionID, err)
		}
		if newest.Kind != bus.LeaderAbsent {
			t.Fatalf("%s's newest entry is of kind %d at revision %d, want none: the registration was written over an unreadable subject", sessionID, newest.Kind, newest.Revision)
		}
		if count := guardSeries(t, registry, sessionStream, "session_registration"); count != 1 {
			t.Fatalf("the series of the session registration's writer reads %d, want 1", count)
		}
	})
	t.Run("A5_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID, never = "ses_guarded_registration_read", "ses_guarded_never_registered"
		registry := metrics.New()
		reg := openGuardedRegistry(t, unreadableSubject(t, setupNATS(t).Conn, bus.SessionBucket, sessionID), registry)
		if count := guardSeries(t, registry, sessionStream, "session_read"); count != 0 {
			t.Fatalf("before any read the series of the session registry's read reads %d, want 0", count)
		}

		for i, read := range []struct {
			name string
			call func(context.Context, string) (SessionEntry, error)
		}{{"RefreshFromLeader", reg.RefreshFromLeader}, {"RefreshConfirmed", func(ctx context.Context, sessionID string) (SessionEntry, error) {
			return reg.RefreshConfirmed(ctx, sessionID, nil)
		}}} {
			entry, err := read.call(testwait.Context(t), sessionID)
			if errors.Is(err, natsgo.ErrKeyNotFound) || !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("%s of a subject the leader lists and cannot read answered %+v, %v; want ErrUnreadableSubject, never a missing session", read.name, entry, err)
			}
			if count := guardSeries(t, registry, sessionStream, "session_read"); count != int64(i+1) {
				t.Fatalf("after %s the series of the session registry's read reads %d, want %d", read.name, count, i+1)
			}
			if _, err := read.call(testwait.Context(t), never); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("%s of a subject the leader does not list answered %v, want a missing session (nats.ErrKeyNotFound)", read.name, err)
			}
		}
	})
	t.Run("A6", func(t *testing.T) {
		t.Parallel()
		const sessionID, principal = "ses_guarded_known", "person:example"
		registry := metrics.New()
		fixture := unreadableSubject(t, setupHeldNATS(t).Conn, bus.KnownSessionBucket, sessionID)
		known := openGuardedKnown(t, fixture, registry)
		if count := guardSeries(t, registry, knownStream, "known_session_record"); count != 0 {
			t.Fatalf("before any write the series of the known-session record's writer reads %d, want 0", count)
		}

		ctx := testwait.Context(t)
		if err := known.TouchWithin(ctx, sessionID, SessionEntry{MachineID: "example-host"}, nil); err != nil {
			t.Fatalf("a heartbeat of a session whose record the leader reads none of answered %v, want nothing written and no error", err)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_record"); count != 0 {
			t.Fatalf("after a heartbeat that writes nothing the series of the known-session record's writer reads %d, want 0", count)
		}
		admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the admission of a session whose record the leader lists and cannot read answered %+v, %v; want ErrPrincipalUnrecorded from an unreadable subject, since the record may name another", admission, err)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_read"); count != 1 {
			t.Fatalf("after the refused admission the series of the known-session read reads %d, want 1", count)
		}
		fixture.unlistedOnce(t)
		admission, err = known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
		if err != nil || admission.Revision() != 0 {
			t.Fatalf("the admission of a session whose record the leader does not list answered revision %d, %v; want revision 0", admission.Revision(), err)
		}
		err = known.RecordRegistrationWithin(ctx, admission, KnownSession{SessionID: sessionID, Principal: principal}, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("a registration's record over a subject the leader lists and cannot read answered %v, want ErrPrincipalUnrecorded from an unreadable subject", err)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_record"); count != 1 {
			t.Fatalf("after the registration's write the series of the known-session record's writer reads %d, want 1", count)
		}
		kv, _ := known.watch().Handle()
		newest, err := kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's newest entry: %v", sessionID, err)
		}
		if newest.Kind != bus.LeaderAbsent {
			t.Fatalf("%s's newest entry is of kind %d at revision %d, want none: a record was written over an unreadable subject", sessionID, newest.Kind, newest.Revision)
		}
	})
	t.Run("A6_expiry_walk", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		known := openGuardedKnown(t, unreadableSubject(t, setupHeldNATS(t).Conn, bus.KnownSessionBucket, ExpiryWalkKey), registry)
		if count := guardSeries(t, registry, knownStream, "known_session_expiry_walk"); count != 0 {
			t.Fatalf("before any write the series of the expiry walk's writer reads %d, want 0", count)
		}

		ctx := testwait.Context(t)
		_, revision, found, err := known.ReadExpiryWalk(ctx)
		if err != nil || found || revision != 0 {
			t.Fatalf("the read of a place that the leader lists and does not return answered revision %d, found %t, %v; want revision 0, which the write guards", revision, found, err)
		}
		written, stored, err := known.WriteExpiryWalk(ctx, ExpiryWalk{StreamID: "stream-a", Through: 7}, revision)
		if stored || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the walk's write over a place that the leader lists and cannot read answered revision %d, stored %t, %v; want ErrUnreadableSubject", written, stored, err)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_expiry_walk"); count != 1 {
			t.Fatalf("after the refused write the series of the expiry walk's writer reads %d, want 1", count)
		}
		if walk, held := known.CachedExpiryWalk(); held {
			t.Fatalf("after the refused write the store's own copy holds %+v, want none", walk)
		}
		kv, _ := known.watch().Handle()
		if newest, err := kv.ReadFromLeader(ctx, ExpiryWalkKey); err != nil || newest.Kind != bus.LeaderAbsent {
			t.Fatalf("the place's newest entry is of kind %d at revision %d (%v), want none: a place was written over an unreadable one", newest.Kind, newest.Revision, err)
		}
	})
	t.Run("A6_expiry_walk_first_place", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		known := openKnownOn(t, setupHeldNATS(t).Conn, time.Now, WithKnownSessionUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)))
		ctx := testwait.Context(t)
		first := ExpiryWalk{StreamID: "stream-a", Through: 7}
		written, stored, err := known.WriteExpiryWalk(ctx, first, 0)
		if err != nil || !stored || written == 0 {
			t.Fatalf("the first write of the place answered revision %d, stored %t, %v; want it stored", written, stored, err)
		}
		if _, stored, err := known.WriteExpiryWalk(ctx, ExpiryWalk{StreamID: "stream-a", Through: 1}, 0); err != nil || stored {
			t.Fatalf("a second first write answered stored %t, %v; want another listener's place kept and no error", stored, err)
		}
		if walk, revision, found, err := known.ReadExpiryWalk(ctx); err != nil || !found || revision != written || walk != first {
			t.Fatalf("the place is %+v at revision %d, found %t, %v; want %+v at %d", walk, revision, found, err, first, written)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_expiry_walk"); count != 0 {
			t.Fatalf("the series of the expiry walk's writer reads %d, want 0", count)
		}
	})
	t.Run("A6_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID, never = "ses_guarded_known_read", "ses_guarded_never_known"
		registry := metrics.New()
		known := openGuardedKnown(t, unreadableSubject(t, setupHeldNATS(t).Conn, bus.KnownSessionBucket, sessionID), registry)
		if count := guardSeries(t, registry, knownStream, "known_session_read"); count != 0 {
			t.Fatalf("before any read the series of the known-session read reads %d, want 0", count)
		}

		record, found, err := known.Read(testwait.Context(t), sessionID)
		if found || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the known-session read of a subject the leader lists and cannot read answered %+v, found %t, %v; want ErrUnreadableSubject, never an unknown session", record, found, err)
		}
		if count := guardSeries(t, registry, knownStream, "known_session_read"); count != 1 {
			t.Fatalf("the series of the known-session read reads %d, want 1", count)
		}
		if _, found, err := known.Read(testwait.Context(t), never); found || err != nil {
			t.Fatalf("the known-session read of a subject the leader does not list answered found %t, %v; want an unknown session and no error", found, err)
		}
	})
}
