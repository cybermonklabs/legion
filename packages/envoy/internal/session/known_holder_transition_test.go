package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWholeReadNamesTheHolderByTheHeadItFollowed(t *testing.T) {
	const id, eve, key = "ses_holder_followed", "person:eve@example.com", "eve-key-thumbprint"
	ctx := testwait.Context(t)
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	if err := register(t, known, KnownSession{SessionID: id, Topics: kvchunktest.Topics("followed", 600), Principal: eve, KeyThumbprint: key}); err != nil {
		t.Fatal(err)
	}
	kv := rawKnown(t, conn)
	stale, err := kv.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := kvchunk.ReadLayout(stale.Value())
	if err != nil || !layout.Chunked() || bytes.Contains(stale.Value(), []byte(`"key_principal"`)) {
		t.Fatalf("fixture: want a chunked head that names no key holder, got %v (%v)", layout, err)
	}
	inline, err := json.Marshal(KnownSession{SessionID: id, Principal: eve, PrincipalRecorded: true, KeyThumbprint: key, LastSeen: time.Now().UnixMilli()})
	if err != nil || bytes.Contains(inline, []byte(`"key_principal`)) {
		t.Fatalf("fixture: want an inline record with no holder fields, got %s (%v)", inline, err)
	}
	newer, err := kv.Update(id, inline, stale.Revision())
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete(layout.Keys()[0]); err != nil {
		t.Fatal(err)
	}
	handle, _ := known.watch().Handle()
	held, err := readStored(ctx, knownHeld{kv: handle}, id, bus.LeaderEntry{Kind: bus.LeaderPut, Value: stale.Value(), Revision: stale.Revision()})
	if err != nil || held.revision != newer {
		t.Fatalf("control: the read of the stale head answered revision %d, %v; want it to follow the inline record at %d", held.revision, err, newer)
	}
	if holder := held.record.keyHolder(); holder != eve || held.record.KeyPrincipalThumbprint != "" {
		t.Fatalf("the inline record read through the stale chunked head names holder %q with key_principal_thumbprint %q; want the recorded principal %q and no unknown-holder mark", holder, held.record.KeyPrincipalThumbprint, eve)
	}
}

func TestAnEarlierBuildsChunkedHeadNamesNoHolderAfterARewriteOrAClear(t *testing.T) {
	const ada, eve = "person:ada@example.com", "person:eve@example.com"
	const key = "ada-key-thumbprint"
	for _, kept := range []struct{ name, thumbprint string }{
		{"chunks keep the holder of the current key", key},
		{"chunks keep the holder of an earlier key", "ada-earlier-key-thumbprint"},
	} {
		for _, name := range []string{"metadata rewrite to inline", "cleared damaged record", "cleared whole record", "scope rewrite", "last-seen rewrite"} {
			t.Run(kept.name+"/"+name, func(t *testing.T) {
				const id = "ses_holder_transition"
				ctx := testwait.Context(t)
				conn := kvchunktest.SmallPayloadNATS(t)
				known := openKnownOn(t, conn, stillNow())
				if err := register(t, known, KnownSession{SessionID: id, Topics: kvchunktest.Topics("holder", 600), Principal: eve, KeyThumbprint: key, KeyPrincipal: ada, KeyPrincipalThumbprint: kept.thumbprint}); err != nil {
					t.Fatal(err)
				}
				kv := rawKnown(t, conn)
				head, err := kv.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				layout, err := kvchunk.ReadLayout(head.Value())
				if err != nil || !layout.Chunked() {
					t.Fatalf("fixture: want a chunked record, got %v (%v)", layout, err)
				}
				fields := []byte(`"key_principal":"` + ada + `","key_principal_thumbprint":"` + kept.thumbprint + `",`)
				if bytes.Count(head.Value(), fields) != 1 {
					t.Fatal("fixture: missing holder fields in chunked head")
				}
				stripped, err := kv.Update(id, bytes.Replace(head.Value(), fields, nil, 1), head.Revision())
				if err != nil {
					t.Fatal(err)
				}
				refused := errors.New("continuity refused")
				var holder string
				checkEve := func(a Admission) error {
					holder = a.KeyPrincipal()
					if _, _, allowed, _ := a.RegistrationKey("eve-new-key", "", a.KeyPrincipal() == eve); !allowed {
						return refused
					}
					return nil
				}
				if _, err := known.AdmitRegistration(ctx, id, eve, nil, checkEve); !errors.Is(err, refused) || holder != "" {
					t.Fatalf("control: the earlier build's head must name no holder and refuse Eve's new key, got holder %q, %v", holder, err)
				}
				proveAndFail := func() {
					t.Helper()
					if _, err := known.AdmitRegistration(ctx, id, ada, nil, func(a Admission) error {
						if _, _, allowed, _ := a.RegistrationKey(key, "", false); !allowed {
							return refused
						}
						return nil
					}); err != nil {
						t.Fatalf("control: the current key could not clear the record: %v", err)
					}
				}
				switch name {
				case "metadata rewrite to inline":
					if err := known.ReconcileTopicsWithin(ctx, id, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return kvchunktest.Topics("holder", 0), true, nil }, nil); err != nil {
						t.Fatal(err)
					}
					after, err := kv.Get(id)
					if err != nil || kvchunk.IsManifest(after.Value()) {
						t.Fatalf("control: metadata rewrite did not make an inline record: %v", err)
					}
				case "cleared damaged record":
					if err := kv.Delete(layout.Keys()[0]); err != nil {
						t.Fatal(err)
					}
					proveAndFail()
				case "cleared whole record":
					proveAndFail()
				case "scope rewrite":
					claim := ClaimRegistration{AdmissionToken: "admission-holder", UpdatedAt: 1000}
					holds := func(context.Context) (SessionEntry, bool, error) {
						return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt}, true, nil
					}
					if err := known.RecordClaimScopeWithin(ctx, id, []string{"PRIV"}, claim, holds, nil); err != nil {
						t.Fatal(err)
					}
				case "last-seen rewrite":
					heartbeat := time.Now().Add(time.Hour).UnixMilli()
					if err := known.recordLastHeartbeat(ctx, id, SessionEntry{UpdatedAt: heartbeat, CredentialAt: heartbeat}, nil); err != nil {
						t.Fatal(err)
					}
				}
				if after, err := kv.Get(id); err != nil || after.Revision() == stripped {
					t.Fatalf("control: the %s wrote no record over revision %d: %v", name, stripped, err)
				}
				holder = ""
				admission, err := known.AdmitRegistration(ctx, id, eve, nil, checkEve)
				if !errors.Is(err, refused) || holder != "" {
					t.Fatalf("after %s the record names holder %q and Eve's new key answered %v (admission holder %q, key %q); want no holder named and Eve refused", name, holder, err, admission.KeyPrincipal(), admission.HeldKey())
				}
			})
		}
	}
}

func TestAPrincipalClearKeepsTheKeyHolderAnEarlierBuildLeftUnnamed(t *testing.T) {
	t.Parallel()
	const id, ada, eve, key = "ses_holder_unnamed", "person:ada@example.com", "person:eve@example.com", "eve-key-thumbprint"
	ctx := testwait.Context(t)
	known := openKnown(t, stillNow())
	inline, err := json.Marshal(KnownSession{SessionID: id, Principal: eve, PrincipalRecorded: true, KeyThumbprint: key, LastSeen: time.Now().UnixMilli()})
	if err != nil || bytes.Contains(inline, []byte(`"key_principal`)) {
		t.Fatalf("fixture: want an inline record with no holder fields, got %s (%v)", inline, err)
	}
	if _, err := known.watch().KV().Put(id, inline); err != nil {
		t.Fatalf("fixture: write the earlier build's record: %v", err)
	}
	var holder string
	readHolder := func(a Admission) error {
		holder = a.KeyPrincipal()
		return nil
	}
	cleared, err := known.AdmitRegistration(ctx, id, ada, nil, readHolder)
	if err != nil || !cleared.ClearTried() || holder != eve {
		t.Fatalf("control: ada's admission answered %v (clear tried %t) after reading holder %q; the test needs %q read as the holder and the principal cleared", err, cleared.ClearTried(), holder, eve)
	}
	stored := storedRecord(t, known, id)
	if stored.Principal != "" || stored.PrincipalRecorded {
		t.Fatalf("control: the record after the clear names principal %q (recorded %t); want none", stored.Principal, stored.PrincipalRecorded)
	}
	if got := stored.keyHolder(); got != eve {
		t.Errorf("the record the clear wrote names holder %q (key_principal %q, key_principal_thumbprint %q); want %q, the holder read before the clear", got, stored.KeyPrincipal, stored.KeyPrincipalThumbprint, eve)
	}
	if got := cleared.KeyPrincipal(); got != eve {
		t.Errorf("the admission that cleared the principal names holder %q; want %q", got, eve)
	}
	holder = ""
	var rekey string
	if _, err := known.AdmitRegistration(ctx, id, eve, nil, func(a Admission) error {
		_, _, _, rekey = a.RegistrationKey("eve-new-key", "", a.KeyPrincipal() == eve)
		return readHolder(a)
	}); err != nil {
		t.Fatalf("admit eve's registration after the clear: %v", err)
	}
	if holder != eve || rekey != RekeyBySamePerson {
		t.Errorf("after the clear eve's admission names holder %q and re-keys her new key by %q; want %q and %q", holder, rekey, eve, RekeyBySamePerson)
	}
}
