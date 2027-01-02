package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// If this test fails because it is brittle, delete it.
func TestOnlyARegistrationChangesTheAdmissionToken(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg := givenUpRegistry(t, client)
	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const key = "admission-preserved"
	const admitted = "0123456789abcdef0123456789abcdef"
	stored := func() (SessionEntry, map[string]json.RawMessage) {
		t.Helper()
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeEntry(key, entry.Value())
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		return decoded, fields
	}
	if err := reg.Put(key, SessionEntry{MachineID: "listener", AdmissionToken: admitted}); err != nil {
		t.Fatal(err)
	}
	if entry, _ := stored(); entry.UpdatedAt == 0 || entry.AdmissionToken != admitted {
		t.Fatalf("the registration's write stored %+v", entry)
	}
	seed := func(t *testing.T) {
		t.Helper()
		if _, err := kv.Put(key, []byte(`{"session_id":"admission-preserved","machine_id":"listener","projects":[],"updated_at":9,"admission_token":"`+admitted+`","newer_field":{"keep":true}}`)); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name   string
		renews bool
		write  func() error
	}{
		{"role claim", true, func() error {
			_, _, _, err := reg.PutClearingGap(t.Context(), key, "listener", true)
			return err
		}},
		{"claim credential", false, func() error {
			_, err := reg.ClaimCredentialWithin(t.Context(), key, ClaimRegistration{UpdatedAt: 9}, TokenProjects{Named: []string{"PRIV"}}, true)
			return err
		}},
		{"edge renewal", true, func() error {
			_, err := reg.RenewWithin(t.Context(), key, func(SessionEntry) bool { return true }, nil)
			return err
		}},
		{"gap set", false, func() error { return reg.SetRepositoryGap(t.Context(), key, "owed", nil) }},
		{"served elsewhere", false, func() error { return reg.MarkServedElsewhere(t.Context(), key, admitted, nil) }},
		{"gap clear", false, func() error {
			if err := reg.SetRepositoryGap(t.Context(), key, "owed", nil); err != nil {
				return err
			}
			return reg.ClearRepositoryGap(t.Context(), key, "owed", nil)
		}},
		{"unchanged registration", true, func() error {
			read, err := kv.Get(key)
			if err != nil {
				return err
			}
			entry, err := DecodeEntry(key, read.Value())
			if err != nil {
				return err
			}
			_, _, lost, err := reg.PutAt(t.Context(), key, entry, read.Revision(), nil)
			if err == nil && lost {
				return errors.New("the unchanged registration lost its write at the revision it read")
			}
			return err
		}},
		{"unchanged rewrite", false, func() error {
			_, outcome, err := reg.RewriteUnchanged(t.Context(), key, nil)
			if err == nil && outcome != RewriteLanded {
				return fmt.Errorf("the unchanged rewrite ended with outcome %d, want RewriteLanded", outcome)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed(t)
			if err := row.write(); err != nil {
				t.Fatal(err)
			}
			entry, fields := stored()
			if entry.AdmissionToken != admitted {
				t.Fatal("a write that admits nothing changed the admission token")
			}
			if renewed := entry.UpdatedAt != 9; renewed != row.renews {
				t.Fatalf("the write stored updated_at %d over 9, want it renewed: %t", entry.UpdatedAt, row.renews)
			}
			var extra map[string]bool
			if err := json.Unmarshal(fields["newer_field"], &extra); err != nil || len(extra) != 1 || !extra["keep"] {
				t.Fatalf("the write changed the unknown field to %s (%v), want keep=true", fields["newer_field"], err)
			}
		})
	}
	if _, _, _, err := reg.PutClearingGap(t.Context(), "claim-without-admission", "listener", true); err != nil {
		t.Fatal(err)
	}
	bare, err := reg.Get("claim-without-admission")
	if err != nil {
		t.Fatal(err)
	}
	if bare.AdmissionToken != "" {
		t.Fatal("a role claim over no record minted an admission token")
	}
}

func TestARecordFromBeforeTheTokenDecodesWithNone(t *testing.T) {
	t.Parallel()
	entry, err := DecodeEntry("old", []byte(`{"machine_id":"listener","updated_at":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if entry.AdmissionToken != "" {
		t.Fatalf("a record from an earlier build decoded as %+v", entry)
	}
}

func TestTheWordOnAnotherPathEndsWithTheNextRegistration(t *testing.T) {
	t.Parallel()
	reg := openBindingRegistry(t, setupNATS(t))
	const id = "ses_elsewhere"
	registers := func(admission, copied string) {
		t.Helper()
		if err := reg.Put(id, SessionEntry{MachineID: "listener", AdmissionToken: admission, ElsewhereAdmission: copied}); err != nil {
			t.Fatal(err)
		}
	}
	after := func(what, admission string, want bool) {
		t.Helper()
		if err := reg.MarkServedElsewhere(t.Context(), id, admission, nil); err != nil {
			t.Fatal(err)
		}
		if entry, err := reg.Refresh(t.Context(), id); err != nil || entry.ServedElsewhere() != want {
			t.Errorf("%s: the entry %+v, %v says %t, want %t", what, entry, err, entry.ServedElsewhere(), want)
		}
	}
	if err := reg.MarkServedElsewhere(t.Context(), id, "first", nil); err != nil {
		t.Errorf("without an entry: %v", err)
	}
	registers("first", "")
	after("the word since the registration", "first", true)
	registers("second", "first")
	after("the same word again, after a registration of a build that copies the field", "first", false)
	after("a word since that registration", "second", true)
	registers("", "")
	after("a registration that names no admission", "", false)
}

func TestASessionWhosePathHasEndedIsGoneUntilItsNextRegistration(t *testing.T) {
	t.Parallel()
	reg := openBindingRegistry(t, setupNATS(t))
	const id = "ses_path_ended"
	registers := func(admission, copied string) {
		t.Helper()
		if err := reg.Put(id, SessionEntry{MachineID: "listener", AdmissionToken: admission, EndedAdmission: copied}); err != nil {
			t.Fatal(err)
		}
	}
	is := func(when string, want State) {
		t.Helper()
		entry, err := reg.Refresh(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, cached := reg.Lookup(id); cached != want || reg.EntryState(entry) != want || entry.ServedElsewhere() != (want == Gone) {
			t.Errorf("%s: the entry %+v is %s and %s in the cache, want %s", when, entry, reg.EntryState(entry), cached, want)
		}
	}
	registers("first", "")
	if err := reg.MarkServedElsewhere(t.Context(), id, "first", nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkPathEnded(t.Context(), id, "first", nil); err != nil {
		t.Fatal(err)
	}
	is("once its path has ended, after the word of another path", Gone)
	registers("second", "first")
	is("after a registration of a build that copies the field", Live)
	if err := reg.MarkPathEnded(t.Context(), id, "first", nil); err != nil {
		t.Fatal(err)
	}
	is("after a late word on the registration before", Live)
	if err := reg.MarkPathEnded(t.Context(), id, "second", nil); err != nil {
		t.Fatal(err)
	}
	is("once its path has ended, with no word of another path before", Gone)
}
