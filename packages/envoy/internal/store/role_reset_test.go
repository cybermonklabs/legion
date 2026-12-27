//go:build unix

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const resetClaimBody = " {\n \"holder_session_id\":\"ses_reset_holder\", \"claimed_at\":1764758400000, \"previous_session_id\":\"ses_previous\", \"grant_id\":\"1764758400000123-0123456789abcdef0123456789abcdef\", \"holder_epoch\":1764758400000999, \"holder_epoch_grant_id\":\"old-grant\", \"client_instance_id\":\"process-reset\", \"renewed_at\":1764758400010, \"renewed_without_process\":true, \"handed_back\":true, \"future\":{\"number\":1e+02,\"array\":[true, null]}\n}\t"

func roleResetBucket(t *testing.T) (string, *bus.Client, bus.KeyValue) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	raw, err := owner.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage, History: 10, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.WrapKeyValue(owner.Connection(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return uri, owner, kv
}

func roleResetClient(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func seedRoleReset(t *testing.T, kv bus.KeyValue, kind string) uint64 {
	t.Helper()
	const role = "legion-reviewer"
	if kind == "absent" {
		return 0
	}
	revision, err := kv.Put(role, []byte(resetClaimBody))
	if err != nil {
		t.Fatal(err)
	}
	if kind == "marker" {
		if err := kv.DeleteWithHeader(testwait.Context(t), role, revision, nats.Header{
			roleEpochHeader: {"1764758400000999"},
			"Envoy-Future":  {"one", "two"},
		}); err != nil {
			t.Fatal(err)
		}
		entry, err := kv.ReadFromLeader(testwait.Context(t), role)
		if err != nil || entry.Kind != bus.LeaderMarker {
			t.Fatalf("seed marker = %+v, %v", entry, err)
		}
		return entry.Revision
	}
	return revision
}

func requireRoleResetSnapshot(t *testing.T, got ClaimReset, absent bool, revision uint64) {
	t.Helper()
	if got.Revision != revision || got.Absent != absent {
		t.Fatalf("reset snapshot = %+v; want revision %d, absent %v", got, revision, absent)
	}
	if absent {
		if !reflect.DeepEqual(got.Claim, RoleClaim{}) {
			t.Fatalf("absent reset invented a holder: %+v", got.Claim)
		}
		return
	}
	claim := got.Claim
	if claim.Revision != revision || claim.HolderSessionID != "ses_reset_holder" || claim.ClaimedAt != 1764758400000 ||
		claim.PreviousSessionID != "ses_previous" || claim.GrantID != "1764758400000123-0123456789abcdef0123456789abcdef" ||
		claim.BoundEpoch != 1764758400000999 || claim.BoundGrantID != "old-grant" || claim.HolderEpoch() != 1764758400000123 ||
		claim.ClientInstanceID != "process-reset" || claim.RenewedAt != 1764758400010 || !claim.RenewedWithoutProcess || !claim.HandedBack ||
		string(claim.unknown["future"]) != `{"number":1e+02,"array":[true, null]}` {
		t.Fatalf("reset changed holder metadata: %+v, unknown %s", claim, claim.unknown["future"])
	}
}

func TestResetRoleClaimFencesHeldOldCASOnFreshConnection(t *testing.T) {
	for _, kind := range []string{"present", "absent", "marker"} {
		for _, reset := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reset_%v", kind, reset), func(t *testing.T) {
				uri, owner, kv := roleResetBucket(t)
				read := seedRoleReset(t, kv, kind)
				proxy := testnats.StartProxy(t, uri)
				old := roleResetClient(t, proxy.URL())
				const role = "legion-reviewer"
				held := proxy.Withhold(testnats.KVSubject(bus.RoleClaimBucket, role), "ses_old_writer")
				t.Cleanup(held.Release)
				type writeAnswer struct {
					ack *nats.PubAck
					err error
				}
				answered := make(chan writeAnswer, 1)
				go func() {
					msg := nats.NewMsg(testnats.KVSubject(bus.RoleClaimBucket, role))
					msg.Data = []byte(`{"holder_session_id":"ses_old_writer"}`)
					msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(read, 10))
					ack, err := old.JS().PublishMsg(msg, nats.Context(testwait.Context(t)))
					answered <- writeAnswer{ack, err}
				}()
				select {
				case <-held.Held():
				case got := <-answered:
					t.Fatalf("old CAS returned without reaching proxy: %+v", got)
				case <-testwait.Context(t).Done():
					t.Fatal("old CAS did not reach proxy")
				}
				var snapshot ClaimReset
				if reset {
					var err error
					snapshot, err = ResetRoleClaim(testwait.Context(t), owner, role)
					if err != nil {
						t.Fatal(err)
					}
					if snapshot.Revision <= read {
						t.Fatalf("reset revision %d did not advance old revision %d", snapshot.Revision, read)
					}
					requireRoleResetSnapshot(t, snapshot, kind != "present", snapshot.Revision)
				}
				held.Release()
				got := testwait.Receive(t, "the exact held old CAS to reach its durable outcome", answered)
				stored, err := kv.ReadFromLeader(testwait.Context(t), role)
				if err != nil {
					t.Fatal(err)
				}
				if !reset {
					if got.err != nil || got.ack == nil || stored.Revision != got.ack.Sequence || string(stored.Value) != `{"holder_session_id":"ses_old_writer"}` {
						t.Fatalf("no-reset control failed to store held CAS: answer %+v, stored %+v", got, stored)
					}
					return
				}
				if !bus.IsCASConflict(got.err) || got.ack != nil {
					t.Fatalf("old CAS crossed reset: %+v", got)
				}
				if stored.Revision != snapshot.Revision {
					t.Fatalf("old CAS changed reset ACK %d: %+v", snapshot.Revision, stored)
				}
				if kind == "present" {
					if stored.Kind != bus.LeaderPut || !bytes.Equal(stored.Value, []byte(resetClaimBody)) {
						t.Fatalf("reset changed raw claim bytes: kind %v, body %q", stored.Kind, stored.Value)
					}
				} else if stored.Kind != bus.LeaderMarker || len(stored.Value) != 0 {
					t.Fatalf("absent reset did not leave a conditional marker: %+v", stored)
				}
				if kind == "marker" && (stored.Header.Get(roleEpochHeader) != "1764758400000999" || !reflect.DeepEqual(stored.Header["Envoy-Future"], []string{"one", "two"})) {
					t.Fatalf("reset discarded existing marker metadata: %v", stored.Header)
				}
				requireRoleResetSnapshot(t, snapshot, kind != "present", stored.Revision)
				if !owner.Connected() || !old.Connected() {
					t.Fatal("reset closed a connection it did not own")
				}
			})
		}
	}
}

func TestResetRoleClaimReturnsAcknowledgedSnapshotNotLaterHolder(t *testing.T) {
	uri, _, kv := roleResetBucket(t)
	read := seedRoleReset(t, kv, "present")
	proxy := testnats.StartProxy(t, uri)
	owner := roleResetClient(t, proxy.URL())
	held := proxy.WithholdPublishAck("KV_"+bus.RoleClaimBucket, read+1)
	t.Cleanup(held.Release)
	type answer struct {
		reset ClaimReset
		err   error
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		answered <- answer{reset, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("reset returned without its stored ACK reaching proxy: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	resetRevision := read + 1
	if _, err := kv.UpdateWithin(ctx, "legion-reviewer", []byte(`{"holder_session_id":"ses_later_holder"}`), resetRevision); err != nil {
		t.Fatal(err)
	}
	held.Release()
	got := testwait.Receive(t, "the reset acknowledgement to return its frozen snapshot", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	requireRoleResetSnapshot(t, got.reset, false, resetRevision)
	current, err := kv.ReadFromLeader(ctx, "legion-reviewer")
	if err != nil || current.Revision <= got.reset.Revision || string(current.Value) != `{"holder_session_id":"ses_later_holder"}` {
		t.Fatalf("later-holder control = %+v, %v", current, err)
	}
}

type resetConnectionKeeper struct {
	started  chan *nats.Conn
	stopping chan *nats.Conn
	exited   chan *nats.Conn
	release  <-chan struct{}
}

func (k *resetConnectionKeeper) Keep(ctx context.Context, conn *nats.Conn) {
	if ctx.Done() == nil {
		return
	}
	k.started <- conn
	<-ctx.Done()
	k.stopping <- conn
	<-k.release
	k.exited <- conn
}

func TestResetRoleClaimClosesAndJoinsItsOwnAttempt(t *testing.T) {
	uri, _, kv := roleResetBucket(t)
	release := make(chan struct{})
	defer close(release)
	keeper := &resetConnectionKeeper{
		started: make(chan *nats.Conn, 1), stopping: make(chan *nats.Conn, 1), exited: make(chan *nats.Conn, 1), release: release,
	}
	owner, err := bus.Connect([]string{uri}, bus.WithCredential(nil, keeper))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	type answer struct {
		reset ClaimReset
		err   error
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		answered <- answer{reset, err}
	}()
	var attempt *nats.Conn
	select {
	case attempt = <-keeper.started:
	case got := <-answered:
		t.Fatalf("reset returned without opening its own attempt: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if attempt == owner.Connection() || attempt.Opts.AllowReconnect || attempt.Opts.ReconnectBufSize != -1 {
		t.Fatal("reset did not own a fresh non-reconnecting physical connection")
	}
	if conn := testwait.Receive(t, "reset to end its credential keeper", keeper.stopping); conn != attempt {
		t.Fatal("reset ended another connection's keeper")
	}
	select {
	case got := <-answered:
		t.Fatalf("reset returned before joining its keeper: %+v", got)
	default:
	}
	release <- struct{}{}
	got := testwait.Receive(t, "reset to return after joining its keeper", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	select {
	case conn := <-keeper.exited:
		if conn != attempt {
			t.Fatal("reset joined another keeper")
		}
	default:
		t.Fatal("reset returned before its keeper exited")
	}
	if !attempt.IsClosed() || !owner.Connected() {
		t.Fatalf("after reset attempt closed=%v, ordinary owner connected=%v", attempt.IsClosed(), owner.Connected())
	}
	stored, err := kv.ReadFromLeader(ctx, "legion-reviewer")
	if err != nil || stored.Kind != bus.LeaderMarker {
		t.Fatalf("owned-connection reset = %+v, %v", stored, err)
	}
	requireRoleResetSnapshot(t, got.reset, true, stored.Revision)
}

func TestResetRoleClaimLostAcknowledgementReturnsNoSnapshot(t *testing.T) {
	for _, kind := range []string{"present", "absent", "marker"} {
		t.Run(kind, func(t *testing.T) {
			uri, _, kv := roleResetBucket(t)
			read := seedRoleReset(t, kv, kind)
			proxy := testnats.StartProxy(t, uri)
			owner := roleResetClient(t, proxy.URL())
			held := proxy.WithholdPublishAck("KV_"+bus.RoleClaimBucket, read+1)
			t.Cleanup(held.Release)
			type answer struct {
				reset ClaimReset
				err   error
			}
			answered := make(chan answer, 1)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			go func() {
				reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
				answered <- answer{reset, err}
			}()
			select {
			case <-held.Held():
			case got := <-answered:
				t.Fatalf("reset returned before actual stored ACK was withheld: %+v", got)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			cancel()
			got := testwait.Receive(t, "reset with an unknown acknowledgement to return", answered)
			if got.err == nil || !reflect.DeepEqual(got.reset, ClaimReset{}) {
				t.Fatalf("unknown reset answered %+v, %v; want error with no snapshot", got.reset, got.err)
			}
			stored, err := kv.ReadFromLeader(testwait.Context(t), "legion-reviewer")
			if err != nil || stored.Revision != read+1 {
				t.Fatalf("lost-ACK reset was not stored once: %+v, %v", stored, err)
			}
			if kind == "present" && !bytes.Equal(stored.Value, []byte(resetClaimBody)) {
				t.Fatalf("lost-ACK reset changed raw bytes: %q", stored.Value)
			}
			if !owner.Connected() {
				t.Fatal("unknown reset ended the ordinary owner")
			}
		})
	}
}

func TestResetRoleClaimCASConflictReturnsNoSnapshot(t *testing.T) {
	uri, _, kv := roleResetBucket(t)
	seedRoleReset(t, kv, "present")
	proxy := testnats.StartProxy(t, uri)
	owner := roleResetClient(t, proxy.URL())
	held := proxy.Withhold(testnats.KVSubject(bus.RoleClaimBucket, "legion-reviewer"), "ses_reset_holder")
	t.Cleanup(held.Release)
	type answer struct {
		reset ClaimReset
		err   error
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		answered <- answer{reset, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("reset returned before its CAS reached proxy: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	later, err := kv.Put("legion-reviewer", []byte(`{"holder_session_id":"ses_racing_holder"}`))
	if err != nil {
		t.Fatal(err)
	}
	held.Release()
	got := testwait.Receive(t, "the stale reset CAS to be refused", answered)
	if got.err == nil || !reflect.DeepEqual(got.reset, ClaimReset{}) {
		t.Fatalf("stale reset = %+v, %v; want error and no snapshot", got.reset, got.err)
	}
	stored, err := kv.ReadFromLeader(ctx, "legion-reviewer")
	if err != nil || stored.Revision != later || string(stored.Value) != `{"holder_session_id":"ses_racing_holder"}` {
		t.Fatalf("stale reset overwrote racing holder: %+v, %v", stored, err)
	}
}

func TestResetRoleClaimRefusesMalformedAndServerWrittenEvidence(t *testing.T) {
	for _, kind := range []string{"malformed", "server_put", "server_marker", "malformed_epoch_marker"} {
		t.Run(kind, func(t *testing.T) {
			_, owner, kv := roleResetBucket(t)
			const role = "legion-reviewer"
			var revision uint64
			var err error
			switch kind {
			case "malformed":
				revision, err = kv.Put(role, []byte(`{}`))
			case "malformed_epoch_marker":
				revision, err = kv.Put(role, []byte(resetClaimBody))
				if err == nil {
					err = kv.DeleteWithHeader(testwait.Context(t), role, revision, nats.Header{roleEpochHeader: {"not-an-epoch"}})
					if err == nil {
						revision = testnats.LastSequence(t, owner.Connection(), bus.RoleClaimBucket, role)
					}
				}
			default:
				_, err = kv.Put("legion-source", []byte(resetClaimBody))
				if err == nil && kind == "server_marker" {
					err = kv.Delete("legion-source")
				}
				if err == nil {
					revision = testnats.ServerCopiesKey(t, owner.Connection(), bus.RoleClaimBucket, role, bus.RoleClaimBucket, "legion-source")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := ResetRoleClaim(testwait.Context(t), owner, role)
			if err == nil || !reflect.DeepEqual(got, ClaimReset{}) {
				t.Fatalf("%s reset = %+v, %v; want refusal with no snapshot", kind, got, err)
			}
			stored := testnats.LastSequence(t, owner.Connection(), bus.RoleClaimBucket, role)
			if stored != revision {
				t.Fatalf("%s reset changed revision %d to %d", kind, revision, stored)
			}
		})
	}
}

func TestResetRoleClaimRefusesMissingBucketAndInvalidInput(t *testing.T) {
	t.Run("missing_bucket", func(t *testing.T) {
		owner := roleResetClient(t, testnats.URL(t))
		got, err := ResetRoleClaim(testwait.Context(t), owner, "legion-reviewer")
		if err == nil || !reflect.DeepEqual(got, ClaimReset{}) {
			t.Fatalf("missing bucket reset = %+v, %v", got, err)
		}
		if _, err := owner.JS().KeyValue(bus.RoleClaimBucket); !errors.Is(err, nats.ErrBucketNotFound) {
			t.Fatalf("reset created absent claim bucket: %v", err)
		}
	})
	t.Run("invalid_input", func(t *testing.T) {
		_, owner, kv := roleResetBucket(t)
		for _, role := range []string{"", "legion..reviewer", "legion-Reviewer", "legion-reviewer.*", "OTHER.legion-infra-reviewer"} {
			got, err := ResetRoleClaim(testwait.Context(t), owner, role)
			if err == nil || !reflect.DeepEqual(got, ClaimReset{}) {
				t.Errorf("invalid role %q reset = %+v, %v", role, got, err)
			}
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		cancel()
		got, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, ClaimReset{}) {
			t.Fatalf("canceled reset = %+v, %v", got, err)
		}
		stored, err := kv.ReadFromLeader(testwait.Context(t), "legion-reviewer")
		if err != nil || stored.Kind != bus.LeaderAbsent {
			t.Fatalf("refused inputs changed storage: %+v, %v", stored, err)
		}
	})
}

func TestResetRoleClaimRejectsListedButUnreadableSubject(t *testing.T) {
	uri, observer, kv := roleResetBucket(t)
	revision := seedRoleReset(t, kv, "present")
	relay := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, func([]byte) ([]byte, error) {
		return []byte(`{"last_by_subj":"$KV.envoy_roles.legion-no-record"}`), nil
	})
	owner := roleResetClient(t, relay.URL())
	got, err := ResetRoleClaim(testwait.Context(t), owner, "legion-reviewer")
	if err == nil || !reflect.DeepEqual(got, ClaimReset{}) {
		t.Fatalf("listed-but-unreadable reset = %+v, %v; want refusal and no snapshot", got, err)
	}
	stored, err := kv.ReadFromLeader(testwait.Context(t), "legion-reviewer")
	if err != nil || stored.Revision != revision || !bytes.Equal(stored.Value, []byte(resetClaimBody)) {
		t.Fatalf("listed-but-unreadable reset changed the holder: %+v, %v", stored, err)
	}
	if !observer.Connected() {
		t.Fatal("unreadable reset closed the observer")
	}
}

func TestResetRoleClaimRejectsReplacedHistoryAfterStoredAcknowledgement(t *testing.T) {
	uri, observer, kv := roleResetBucket(t)
	read := seedRoleReset(t, kv, "present")
	proxy := testnats.StartProxy(t, uri)
	owner := roleResetClient(t, proxy.URL())
	held := proxy.WithholdPublishAck("KV_"+bus.RoleClaimBucket, read+1)
	t.Cleanup(held.Release)
	type answer struct {
		reset ClaimReset
		err   error
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		answered <- answer{reset, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("reset returned before its stored ACK reached proxy: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := observer.JS().DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatal(err)
	}
	replaced, err := observer.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: nats.MemoryStorage, History: 10, Replicas: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replaced.Put("legion-reviewer", []byte(`{"holder_session_id":"ses_replacement_history"}`)); err != nil {
		t.Fatal(err)
	}
	held.Release()
	got := testwait.Receive(t, "reset to reject an acknowledgement from replaced history", answered)
	if got.err == nil || !reflect.DeepEqual(got.reset, ClaimReset{}) {
		t.Fatalf("replaced-history reset = %+v, %v; want refusal and no snapshot", got.reset, got.err)
	}
	current, err := replaced.Get("legion-reviewer")
	if err != nil || string(current.Value()) != `{"holder_session_id":"ses_replacement_history"}` {
		t.Fatalf("reset changed replacement history: %v, %v", current, err)
	}
}

func TestResetRoleClaimUsesOnlyFreshConnectionForStorage(t *testing.T) {
	uri, _, kv := roleResetBucket(t)
	seedRoleReset(t, kv, "present")
	proxy := testnats.StartProxy(t, uri)
	owner := roleResetClient(t, proxy.URL())
	held := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.RoleClaimBucket, "")
	t.Cleanup(held.Release)
	type answer struct {
		reset ClaimReset
		err   error
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		reset, err := ResetRoleClaim(ctx, owner, "legion-reviewer")
		answered <- answer{reset, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("reset returned without opening the existing bucket: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	owner.Close()
	held.Release()
	got := testwait.Receive(t, "reset to finish on its fresh connection after its owner closes", answered)
	if got.err != nil {
		t.Fatalf("reset used the owner's ended storage connection: %v", got.err)
	}
	stored, err := kv.ReadFromLeader(ctx, "legion-reviewer")
	if err != nil || stored.Kind != bus.LeaderPut || !bytes.Equal(stored.Value, []byte(resetClaimBody)) {
		t.Fatalf("fresh connection reset = %+v, %v", stored, err)
	}
	requireRoleResetSnapshot(t, got.reset, false, stored.Revision)
}
