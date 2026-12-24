package session

import (
	"bytes"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnEarlierBuildsChunkedHeadNamesNoHolderAfterARewriteOrAClear(t *testing.T) {
	for _, name := range []string{"metadata rewrite to inline", "cleared damaged record", "cleared whole record"} {
		t.Run(name, func(t *testing.T) {
			const id, ada, eve = "ses_holder_transition", "person:ada@example.com", "person:eve@example.com"
			const key = "ada-key-thumbprint"
			ctx := testwait.Context(t)
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			if err := register(t, known, KnownSession{SessionID: id, Topics: kvchunktest.Topics("holder", 600), Principal: eve, KeyThumbprint: key, KeyPrincipal: ada, KeyPrincipalThumbprint: key}); err != nil {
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
			fields := []byte(`"key_principal":"` + ada + `","key_principal_thumbprint":"` + key + `",`)
			if bytes.Count(head.Value(), fields) != 1 {
				t.Fatal("fixture: missing holder fields in chunked head")
			}
			if _, err := kv.Update(id, bytes.Replace(head.Value(), fields, nil, 1), head.Revision()); err != nil {
				t.Fatal(err)
			}
			refused := errors.New("continuity refused")
			checkEve := func(a Admission) error {
				if _, _, allowed, _ := a.RegistrationKey("eve-new-key", "", a.KeyPrincipal() == eve); !allowed {
					return refused
				}
				return nil
			}
			if _, err := known.AdmitRegistration(ctx, id, eve, nil, checkEve); !errors.Is(err, refused) {
				t.Fatalf("control: the earlier build's head must refuse Eve's new key, got %v", err)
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
			}
			admission, err := known.AdmitRegistration(ctx, id, eve, nil, checkEve)
			if !errors.Is(err, refused) {
				t.Fatalf("Eve's new key was not refused after %s; admission names holder %q for old key %q (err=%v)", name, admission.KeyPrincipal(), admission.HeldKey(), err)
			}
		})
	}
}
