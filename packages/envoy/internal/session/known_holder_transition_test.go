package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	record, _, _, revision, err := readKnownWhole(ctx, handle, id, bus.LeaderEntry{Kind: bus.LeaderPut, Value: stale.Value(), Revision: stale.Revision()})
	if err != nil || revision != newer {
		t.Fatalf("control: the read of the stale head answered revision %d, %v; want it to follow the inline record at %d", revision, err, newer)
	}
	if holder := record.keyHolder(); holder != eve || record.KeyPrincipalThumbprint != "" {
		t.Fatalf("the inline record read through the stale chunked head names holder %q with key_principal_thumbprint %q; want the recorded principal %q and no unknown-holder mark", holder, record.KeyPrincipalThumbprint, eve)
	}
}

func TestAnEarlierBuildsChunkedHeadNamesNoHolderAfterARewriteOrAClear(t *testing.T) {
	const ada, eve = "person:ada@example.com", "person:eve@example.com"
	const key = "ada-key-thumbprint"
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	kv := rawKnown(t, conn)
	for _, kept := range []struct{ name, thumbprint string }{
		{"chunks keep the holder of the current key", key},
		{"chunks keep the holder of an earlier key", "ada-earlier-key-thumbprint"},
	} {
		for _, name := range []string{"metadata rewrite to inline", "cleared damaged record", "cleared whole record", "scope rewrite", "last-seen rewrite", "expiry rewrite", "metadata rewrite of a damaged record"} {
			t.Run(kept.name+"/"+name, func(t *testing.T) {
				id := strings.ReplaceAll(t.Name(), "/", "_")
				ctx := testwait.Context(t)
				if err := register(t, known, KnownSession{SessionID: id, Topics: kvchunktest.Topics("holder", 600), Principal: eve, KeyThumbprint: key, KeyPrincipal: ada, KeyPrincipalThumbprint: kept.thumbprint}); err != nil {
					t.Fatal(err)
				}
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
				checkEve := func(a Admission) (StandingEntry, error) {
					holder = a.KeyPrincipal()
					if _, _, allowed, _ := a.RegistrationKey("eve-new-key", "", a.KeyPrincipal() == eve); !allowed {
						return nil, refused
					}
					return nil, nil
				}
				if _, err := known.AdmitRegistration(ctx, id, eve, nil, checkEve); !errors.Is(err, refused) || holder != "" {
					t.Fatalf("control: the earlier build's head must name no holder and refuse Eve's new key, got holder %q, %v", holder, err)
				}
				proveAndFail := func() {
					t.Helper()
					if _, err := known.AdmitRegistration(ctx, id, ada, nil, func(a Admission) (StandingEntry, error) {
						if _, _, allowed, _ := a.RegistrationKey(key, "", false); !allowed {
							return nil, refused
						}
						return nil, nil
					}); err != nil {
						t.Fatalf("control: the current key could not clear the record: %v", err)
					}
				}
				switch name {
				case "metadata rewrite to inline":
					if err := known.RecordWithin(ctx, KnownSession{SessionID: id, Title: "metadata rewrite", Topics: []string{"holder"}}, nil); err != nil {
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
						return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt}, true, nil
					}
					if err := known.RecordClaimScopeWithin(ctx, id, TokenProjects{Named: []string{"PRIV"}}, claim, holds, nil); err != nil {
						t.Fatal(err)
					}
				case "expiry rewrite":
					if err := known.UpdateExpiry(ctx, id, func(record *KnownSession, _ uint64) error {
						record.Expiry = &KnownExpiry{StreamID: "stream-a", RegisteredAfter: 7}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				case "metadata rewrite of a damaged record":
					if err := kv.Delete(layout.Keys()[0]); err != nil {
						t.Fatal(err)
					}
					if err := known.RecordWithin(ctx, KnownSession{SessionID: id, Title: "metadata rewrite", Topics: []string{"holder"}}, nil); err != nil {
						t.Fatal(err)
					}
				case "last-seen rewrite":
					if err := known.recordLastHeartbeat(ctx, id, time.Now().Add(time.Hour).UnixMilli(), nil); err != nil {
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
