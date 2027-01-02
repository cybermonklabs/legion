package roles_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

func bucketsRig(t *testing.T) (*roles.Buckets, *store.Registry, *session.SessionRegistry, nats.JetStreamContext) {
	t.Helper()
	holders, registry, sessions, conn := bucketsRigConn(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return holders, registry, sessions, js
}

func bucketsRigConn(t *testing.T) (*roles.Buckets, *store.Registry, *session.SessionRegistry, *nats.Conn) {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := bustest.Connect(t, url)
	registry, err := store.Open(t.Context(), conn)
	if err != nil {
		t.Fatalf("open the role registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionTTL(2*time.Minute))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	return roles.NewBuckets(client, roles.Windows{}), registry, sessions, conn
}

func TestBucketsReadAClaimAsTheRegistryWroteIt(t *testing.T) {
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if claim, err := roles.NewBuckets(client, roles.Windows{}).RoleClaim(context.Background(), "reviewer"); err != nil || claim.HolderSessionID != "" {
		t.Fatalf("the claim with no role bucket is %+v, %v; want none", claim, err)
	}

	holders, registry, _, js := bucketsRig(t)
	if _, _, err := registry.SetRole("ses_holder", "test-machine", "reviewer", false); err != nil {
		t.Fatalf("claim the role: %v", err)
	}
	kv, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	stored, err := kv.Get("reviewer")
	if err != nil {
		t.Fatalf("read the stored claim: %v", err)
	}
	if claim, err := holders.RoleClaim(context.Background(), "reviewer"); err != nil || claim.HolderSessionID != "ses_holder" || claim.Revision != stored.Revision() {
		t.Fatalf("the claim is %+v, %v; want ses_holder's at revision %d", claim, err, stored.Revision())
	}
	legacy, err := kv.Put("legacy", []byte("ses_legacy"))
	if err != nil {
		t.Fatalf("store a bare claim: %v", err)
	}
	if claim, err := holders.RoleClaim(context.Background(), "legacy"); err != nil || claim.HolderSessionID != "ses_legacy" || claim.Revision != legacy {
		t.Fatalf("the bare claim is %+v, %v; want ses_legacy's at revision %d", claim, err, legacy)
	}
	if claim, err := holders.RoleClaim(context.Background(), "unclaimed"); err != nil || claim.HolderSessionID != "" {
		t.Fatalf("the unclaimed role's claim is %+v, %v; want none", claim, err)
	}
}

func TestBucketsReadNoControllerHolderWhileTheRoleBucketIsAbsent(t *testing.T) {
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if holders, err := roles.NewBuckets(client, roles.Windows{}).ReadControllerHolders(t.Context()); err != nil || holders != nil {
		t.Fatalf("the controller holders with no role bucket are %v, %v; want none", holders, err)
	}

	buckets, _, _, js := bucketsRig(t)
	kv, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	if _, err := kv.Put(contracts.ControllerRoleToken("infra"), []byte(`{"holder_session_id":"ses_controller"}`)); err != nil {
		t.Fatalf("store the controller's claim: %v", err)
	}
	if _, err := kv.Put("reviewer", []byte(`{"holder_session_id":"ses_reviewer"}`)); err != nil {
		t.Fatalf("store the reviewer's claim: %v", err)
	}
	holders, err := buckets.ReadControllerHolders(t.Context())
	if _, held := holders["ses_controller"]; err != nil || len(holders) != 1 || !held {
		t.Fatalf("the controller holders with the role bucket there are %v, %v; want ses_controller alone", holders, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestBucketsDecodeAClaimAsTheRegistryDoesWithinTheirContext(t *testing.T) {
	holders, registry, _, js := bucketsRig(t)
	if _, _, err := registry.SetRole("ses_holder", "test-machine", "reviewer", false); err != nil {
		t.Fatalf("claim the role: %v", err)
	}
	kv, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	if _, err := kv.Put("nobody", []byte(`{"holder_session_id":""}`)); err != nil {
		t.Fatalf("store a claim naming no holder: %v", err)
	}
	if claim, err := holders.RoleClaim(context.Background(), "nobody"); !errors.Is(err, store.ErrMalformedRoleClaim) {
		t.Fatalf("a claim naming no holder read %+v, %v; want store.ErrMalformedRoleClaim", claim, err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := holders.RoleClaim(ended, "reviewer"); !errors.Is(err, context.Canceled) || err.Error() != "read role reviewer's claim: context canceled" {
		t.Fatalf("a claim read under an ended context answered %v, want the context's error naming the read", err)
	}
	if _, err := holders.Holder(ended, "ses_holder"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a session read under an ended context answered %v, want the context's error", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestBucketsJudgeAHolderByItsRegistrationAndNotTheBucketsAge(t *testing.T) {
	holders, _, _, js := bucketsRig(t)
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	holders.Now = judgedAt
	stalled := session.SessionEntry{SelfSubscribed: true, UpdatedAt: judgedMoment.Add(-10 * time.Minute).UnixMilli()}
	stored, err := json.Marshal(stalled)
	if err != nil {
		t.Fatalf("encode the stalled record: %v", err)
	}
	if _, err := kv.Put("ses_stalled", stored); err != nil {
		t.Fatalf("store the stalled record: %v", err)
	}
	entry, err := holders.Holder(context.Background(), "ses_stalled")
	if err != nil || entry.UpdatedAt != stalled.UpdatedAt {
		t.Fatalf("the stalled holder read %+v, %v; want the record the bucket holds", entry, err)
	}
	if state := holders.EntryState(entry); state != session.Unresponsive {
		t.Fatalf("a holder that last registered 10m ago reads %s, want unresponsive on the package's windows", state)
	}
	if seen := holders.LastSeenEntry(context.Background(), "ses_stalled"); seen.UpdatedAt != 0 {
		t.Fatalf("LastSeenEntry is dated %d, want 0: Dispatch remembers no session whose record has gone", seen.UpdatedAt)
	}
	for _, tc := range []struct {
		name    string
		windows roles.Windows
		want    session.State
	}{
		{"windows the registration is inside", roles.Windows{Live: time.Hour, Horizon: 2 * time.Hour, Now: judgedAt}, session.Live},
		{"a gone horizon the registration is past", roles.Windows{Live: time.Minute, Horizon: 2 * time.Minute, Now: judgedAt}, session.Gone},
	} {
		if state := roles.NewBuckets(nil, tc.windows).EntryState(entry); state != tc.want {
			t.Fatalf("%s: the holder reads %s, want %s", tc.name, state, tc.want)
		}
	}
}

func TestBucketsReadAHolderFromTheSessionBucket(t *testing.T) {
	holders, _, sessions, js := bucketsRig(t)
	if err := sessions.Put("ses_live", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Title: "live"}); err != nil {
		t.Fatalf("register the session: %v", err)
	}
	entry, err := holders.Holder(context.Background(), "ses_live")
	if err != nil || !entry.SelfSubscribed || entry.Title != "live" {
		t.Fatalf("the live holder read %+v, %v", entry, err)
	}
	if state := holders.EntryState(entry); state != session.Live {
		t.Fatalf("the holder that just registered reads %s, want live", state)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := kv.Put("ses_garbled", []byte("{not json")); err != nil {
		t.Fatalf("store a garbled session: %v", err)
	}
	for _, tc := range []struct {
		name    string
		session string
	}{
		{"not registered", "ses_missing"},
		{"garbled", "ses_garbled"},
		{"a key nats.go refuses", "ses:bad"},
	} {
		if _, err := holders.Holder(context.Background(), tc.session); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("%s: Holder returned %v, want nats.ErrKeyNotFound", tc.name, err)
		}
	}
}

func TestBucketsReadACopyOfAnotherSessionsRecordAsNoHolder(t *testing.T) {
	holders, _, sessions, conn := bucketsRigConn(t)
	if err := sessions.Put("ses_source", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Title: "source"}); err != nil {
		t.Fatalf("register the source session: %v", err)
	}
	testnats.ServerCopiesKey(t, conn, bus.SessionBucket, "ses_victim", bus.SessionBucket, "ses_source")
	if entry, err := holders.Holder(context.Background(), "ses_victim"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("Holder(ses_victim) over a copy of ses_source's record = %+v, %v; want nats.ErrKeyNotFound", entry, err)
	}
	if entry, err := holders.Holder(context.Background(), "ses_source"); err != nil || entry.Title != "source" {
		t.Fatalf("Holder(ses_source) = %+v, %v; want its record", entry, err)
	}
}
