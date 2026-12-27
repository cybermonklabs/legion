//go:build unix

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	wakeKeyStream  = "KV_envoy_role_leases"
	wakeKeySubject = "$KV.envoy_role_leases.wake-key"
	storedWakeKey  = "\x00\xff\r\n0123456789abcdef0123456789ab"
	otherWakeKey   = "fedcba9876543210\x00\xfe\r\nfedcba987654"
)

type wakeKeyHub struct {
	url  string
	seed string
	js   jetstream.JetStream
}

type wakeKeySnapshot struct {
	value    string
	revision uint64
	messages uint64
	last     uint64
}

type wakeKeyAttempt struct {
	bucket *jsstore.Bucket
	conn   *nats.Conn
	end    context.CancelFunc
}

type wakeKeyAnswer struct {
	key []byte
	err error
}

var wakeKeyEnds = []struct {
	name string
	end  func(cancelCaller context.CancelFunc, attempt *wakeKeyAttempt)
}{
	{"caller", func(cancelCaller context.CancelFunc, _ *wakeKeyAttempt) { cancelCaller() }},
	{"attempt", func(_ context.CancelFunc, attempt *wakeKeyAttempt) { attempt.end() }},
	{"connection", func(_ context.CancelFunc, attempt *wakeKeyAttempt) { attempt.conn.Close() }},
}

func newWakeKeyHub(t *testing.T) *wakeKeyHub {
	t.Helper()
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: serverGrant(natsgrant.RoleStorage())})
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	h := &wakeKeyHub{url: hub.URL(), seed: seed, js: js}
	h.createStore(t, serverStreamID)
	return h
}

func (h *wakeKeyHub) createStore(t *testing.T, streamID string) {
	t.Helper()
	if _, err := h.js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: wakeKeyStream, Subjects: []string{"$KV.envoy_role_leases.>"},
		Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
		AllowDirect: true, AllowAtomicPublish: true, MaxBytes: 1 << 20,
		Metadata: map[string]string{bus.StreamIDMetadataKey: streamID},
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *wakeKeyHub) store(t *testing.T, value []byte, operation string) {
	t.Helper()
	message := &nats.Msg{Subject: wakeKeySubject, Data: value}
	if operation != "" {
		message.Header = nats.Header{"KV-Operation": []string{operation}}
	}
	if _, err := h.js.PublishMsg(testnats.Context(t), message); err != nil {
		t.Fatal(err)
	}
}

func (h *wakeKeyHub) snapshot(t *testing.T) wakeKeySnapshot {
	t.Helper()
	ctx := testnats.Context(t)
	stream, err := h.js.Stream(ctx, wakeKeyStream)
	if err != nil {
		t.Fatal(err)
	}
	state := stream.CachedInfo().State
	got := wakeKeySnapshot{messages: state.Msgs, last: state.LastSeq}
	message, err := stream.GetLastMsgForSubject(ctx, wakeKeySubject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return got
	}
	if err != nil {
		t.Fatal(err)
	}
	got.value, got.revision = string(message.Data), message.Sequence
	return got
}

func (h *wakeKeyHub) requireStored(t *testing.T, want wakeKeySnapshot) {
	t.Helper()
	if got := h.snapshot(t); got != want {
		t.Fatalf("the store holds %+q, want %+q", fmt.Sprint(got), fmt.Sprint(want))
	}
}

func (h *wakeKeyHub) open(t *testing.T, url string) *wakeKeyAttempt {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, url, h.seed, nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	attempt, end := context.WithCancel(t.Context())
	t.Cleanup(end)
	bucket, err := jsstore.NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	return &wakeKeyAttempt{bucket: bucket, conn: conn, end: end}
}

func (h *wakeKeyHub) requireNextAttemptReads(t *testing.T, stored wakeKeySnapshot) {
	t.Helper()
	if len(stored.value) != 32 || stored.revision == 0 {
		t.Fatalf("the ended attempt left %d bytes at revision %d, want a stored 32-byte key", len(stored.value), stored.revision)
	}
	requireWakeKey(t, <-askWakeKey(testnats.Context(t), h.open(t, h.url).bucket), stored.value)
	h.requireStored(t, stored)
}

func askWakeKey(ctx context.Context, bucket *jsstore.Bucket) <-chan wakeKeyAnswer {
	answered := make(chan wakeKeyAnswer, 1)
	go func() {
		key, err := roleWakeKey(ctx, bucket)
		answered <- wakeKeyAnswer{key: key, err: err}
	}()
	return answered
}

func requireWakeKey(t *testing.T, got wakeKeyAnswer, want string) {
	t.Helper()
	if got.err != nil || string(got.key) != want {
		t.Fatalf("the read answered %x, %v; want the stored key %x", got.key, got.err, want)
	}
}

func requireNoWakeKey(t *testing.T, got wakeKeyAnswer) {
	t.Helper()
	if got.err == nil || got.key != nil {
		t.Fatalf("the read answered %x, %v; want no key and an error", got.key, got.err)
	}
}

func awaitWithheldCreate(t *testing.T, acknowledgement *testnats.HeldReplies, answered <-chan wakeKeyAnswer) {
	t.Helper()
	select {
	case <-acknowledgement.Withheld():
	case got := <-answered:
		t.Fatalf("the read answered %x, %v before its create's acknowledgement was withheld", got.key, got.err)
	case <-testnats.Context(t).Done():
		t.Fatal("the create's acknowledgement was not withheld before the test's deadline")
	}
}

func TestRoleWakeKeyReturnsTheStoredKeyWithoutAWrite(t *testing.T) {
	t.Parallel()
	h := newWakeKeyHub(t)
	h.store(t, []byte(storedWakeKey), "")
	before := h.snapshot(t)
	attempt := h.open(t, h.url)
	for range 2 {
		got := <-askWakeKey(testnats.Context(t), attempt.bucket)
		requireWakeKey(t, got, storedWakeKey)
		clear(got.key)
	}
	h.requireStored(t, before)
}

func TestRoleWakeKeyConcurrentFirstReadsKeepOneKey(t *testing.T) {
	t.Parallel()
	h := newWakeKeyHub(t)
	ctx := testnats.Context(t)
	release := make(chan struct{})
	var readers []<-chan wakeKeyAnswer
	for range 2 {
		relay := testnats.StartUnansweredRelayOn(t, h.url, wakeKeySubject)
		relay.HoldNext(release)
		answered := askWakeKey(ctx, h.open(t, relay.URL()).bucket)
		testnats.AwaitSent(t, relay, 1, "a first wake-key read", answered)
		readers = append(readers, answered)
	}
	h.requireStored(t, wakeKeySnapshot{})
	close(release)
	first := testwait.Receive(t, "the first reader's key", readers[0])
	second := testwait.Receive(t, "the second reader's key", readers[1])
	if len(first.key) != 32 {
		t.Fatalf("the first reader answered %x, %v; want 32 bytes", first.key, first.err)
	}
	requireWakeKey(t, first, string(second.key))
	requireWakeKey(t, second, string(first.key))
	h.requireStored(t, wakeKeySnapshot{value: string(first.key), revision: 1, messages: 1, last: 1})
}

func TestRoleWakeKeyIsCreatedAgainAfterALoss(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		lose     func(t *testing.T, h *wakeKeyHub)
		revision uint64
	}{
		{"deletion marker", func(t *testing.T, h *wakeKeyHub) { h.store(t, nil, "DEL") }, 3},
		{"recreated store", func(t *testing.T, h *wakeKeyHub) {
			if err := h.js.DeleteStream(testnats.Context(t), wakeKeyStream); err != nil {
				t.Fatal(err)
			}
			h.createStore(t, "fedcba9876543210fedcba9876543210")
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newWakeKeyHub(t)
			attempt := h.open(t, h.url)
			lost := <-askWakeKey(testnats.Context(t), attempt.bucket)
			requireWakeKey(t, lost, h.snapshot(t).value)
			row.lose(t, h)
			created := <-askWakeKey(testnats.Context(t), attempt.bucket)
			if created.err != nil || len(created.key) != 32 || bytes.Equal(created.key, lost.key) {
				t.Fatalf("the read after the loss answered %x, %v; want 32 new bytes, not the lost %x", created.key, created.err, lost.key)
			}
			stored := wakeKeySnapshot{value: string(created.key), revision: row.revision, messages: 1, last: row.revision}
			h.requireStored(t, stored)
			requireWakeKey(t, <-askWakeKey(testnats.Context(t), attempt.bucket), stored.value)
			h.requireStored(t, stored)
		})
	}
}

func TestRoleWakeKeyCreateKeepsAKeyStoredAfterItsAbsenceRead(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marker=%t", marked), func(t *testing.T) {
			h := newWakeKeyHub(t)
			if marked {
				h.store(t, []byte(storedWakeKey), "")
				h.store(t, nil, "DEL")
			}
			relay := testnats.StartUnansweredRelayOn(t, h.url, wakeKeySubject)
			release := make(chan struct{})
			relay.HoldNext(release)
			answered := askWakeKey(testnats.Context(t), h.open(t, relay.URL()).bucket)
			testnats.AwaitSent(t, relay, 1, "the wake-key read", answered)
			h.store(t, []byte(otherWakeKey), "")
			stored := h.snapshot(t)
			close(release)
			requireWakeKey(t, testwait.Receive(t, "the read whose create lost", answered), otherWakeKey)
			h.requireStored(t, stored)
		})
	}
}

func TestRoleWakeKeyLeavesAMalformedKeyUnchanged(t *testing.T) {
	t.Parallel()
	h := newWakeKeyHub(t)
	attempt := h.open(t, h.url)
	for _, row := range []struct {
		name      string
		value     string
		operation string
	}{
		{"empty", "", ""},
		{"31 bytes", storedWakeKey[:31], ""},
		{"fan-out form with a flag", storedWakeKey + "\x01", ""},
		{"hexadecimal text", strings.Repeat("0f", 32), ""},
		{"unknown operation", storedWakeKey, "SET"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.store(t, []byte(row.value), row.operation)
			before := h.snapshot(t)
			if before.value != row.value {
				t.Fatalf("the fixture stored %x, want %x", before.value, row.value)
			}
			for range 2 {
				requireNoWakeKey(t, <-askWakeKey(testnats.Context(t), attempt.bucket))
			}
			h.requireStored(t, before)
		})
	}
}

func TestRoleWakeKeyLeavesAnUnreadableKeyUnchanged(t *testing.T) {
	t.Parallel()
	h := newWakeKeyHub(t)
	h.store(t, []byte(storedWakeKey), "")
	before := h.snapshot(t)
	relay := testnats.StartPublishRewriteRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET."+wakeKeyStream, func([]byte) ([]byte, error) {
		return []byte(`{"last_by_subj":"$KV.envoy_role_leases.never-written"}`), nil
	})
	unreadable := h.open(t, relay.URL())
	for range 2 {
		requireNoWakeKey(t, <-askWakeKey(testnats.Context(t), unreadable.bucket))
	}
	h.requireStored(t, before)
	h.requireNextAttemptReads(t, before)
}

func TestRoleWakeKeyRefusesAStoreReplacedDuringItsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		streamID string
	}{
		{"new identity", "fedcba9876543210fedcba9876543210"},
		{"same identity created again", serverStreamID},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newWakeKeyHub(t)
			h.store(t, []byte(storedWakeKey), "")
			relay := testnats.StartUnansweredRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET."+wakeKeyStream)
			release := make(chan struct{})
			relay.HoldNext(release)
			answered := askWakeKey(testnats.Context(t), h.open(t, relay.URL()).bucket)
			testnats.AwaitSent(t, relay, 1, "the wake-key read", answered)
			if err := h.js.DeleteStream(testnats.Context(t), wakeKeyStream); err != nil {
				t.Fatal(err)
			}
			h.createStore(t, row.streamID)
			h.store(t, []byte(otherWakeKey), "")
			replaced := h.snapshot(t)
			close(release)
			requireNoWakeKey(t, testwait.Receive(t, "the read across the replacement", answered))
			h.requireStored(t, replaced)
			h.requireNextAttemptReads(t, replaced)
		})
	}
}

func TestRoleWakeKeyEndedCallerOrAttemptReadsAndCreatesNothing(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		h := newWakeKeyHub(t)
		if held {
			h.store(t, []byte(storedWakeKey), "")
		}
		before := h.snapshot(t)
		for _, row := range wakeKeyEnds {
			t.Run(fmt.Sprintf("%s/held=%t", row.name, held), func(t *testing.T) {
				attempt := h.open(t, h.url)
				ctx, cancel := context.WithCancel(testnats.Context(t))
				defer cancel()
				row.end(cancel, attempt)
				requireNoWakeKey(t, <-askWakeKey(ctx, attempt.bucket))
				h.requireStored(t, before)
			})
		}
	}
}

func TestRoleWakeKeyEndedDuringAReadReturnsNoKey(t *testing.T) {
	t.Parallel()
	for _, point := range []struct {
		name    string
		subject string
		passed  int
		created bool
	}{
		{"absence read", "$JS.API.STREAM.INFO." + wakeKeyStream, 1, false},
		{"read back", "$JS.API.STREAM.MSG.GET." + wakeKeyStream, 1, true},
	} {
		for _, row := range wakeKeyEnds {
			t.Run(point.name+"/"+row.name, func(t *testing.T) {
				h := newWakeKeyHub(t)
				relay := testnats.StartUnansweredRelayOn(t, h.url, point.subject)
				relay.PassThenDrop(point.passed, 1)
				attempt := h.open(t, relay.URL())
				ctx, cancel := context.WithCancel(testnats.Context(t))
				defer cancel()
				answered := askWakeKey(ctx, attempt.bucket)
				testnats.AwaitSent(t, relay, point.passed+1, "the wake-key read", answered)
				stored := h.snapshot(t)
				if created := stored.revision != 0; created != point.created {
					t.Fatalf("the read reached its %s with a stored key = %t, want %t", point.name, created, point.created)
				}
				row.end(cancel, attempt)
				requireNoWakeKey(t, testwait.Receive(t, "the interrupted read", answered))
				h.requireStored(t, stored)
				if point.created {
					h.requireNextAttemptReads(t, stored)
				}
			})
		}
	}
}

func TestRoleWakeKeyLostCreateAcknowledgementReturnsNoKey(t *testing.T) {
	t.Parallel()
	for _, row := range wakeKeyEnds {
		t.Run(row.name, func(t *testing.T) {
			h := newWakeKeyHub(t)
			hold := testnats.StartReplyHold(t, h.url)
			acknowledgement := hold.Hold(wakeKeySubject)
			attempt := h.open(t, hold.URL())
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			answered := askWakeKey(ctx, attempt.bucket)
			awaitWithheldCreate(t, acknowledgement, answered)
			stored := h.snapshot(t)
			row.end(cancel, attempt)
			requireNoWakeKey(t, testwait.Receive(t, "the read whose create acknowledgement was lost", answered))
			h.requireStored(t, stored)
			h.requireNextAttemptReads(t, stored)
		})
	}
}

func TestRoleWakeKeyUnacknowledgedCreateEndsAtTheCallersDeadline(t *testing.T) {
	t.Parallel()
	h := newWakeKeyHub(t)
	hold := testnats.StartReplyHold(t, h.url)
	acknowledgement := hold.Hold(wakeKeySubject)
	attempt := h.open(t, hold.URL())
	ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	defer cancel()
	answered := askWakeKey(ctx, attempt.bucket)
	awaitWithheldCreate(t, acknowledgement, answered)
	stored := h.snapshot(t)
	requireNoWakeKey(t, testwait.Receive(t, "the read whose create was never acknowledged", answered))
	h.requireStored(t, stored)
	requireWakeKey(t, <-askWakeKey(testnats.Context(t), attempt.bucket), stored.value)
	h.requireNextAttemptReads(t, stored)
}
