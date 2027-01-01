package session

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnEntryTellsItsOwnerFromAnotherCaller(t *testing.T) {
	t.Parallel()
	const ada, eve, own, other = "person:ada@example.com", "person:eve@example.com", "adas-key", "eves-key"
	names := map[EntryOwner]string{OwnerNone: "none", OwnerUnnamed: "unnamed", OwnerCaller: "the caller", OwnerUnkeyed: "another without a key", OwnerAnother: "another"}
	keyed, keyless := NewAdmissionToken(ada, own), NewAdmissionToken(ada, "")
	service := NewAdmissionToken("oidc:a-service", "")
	opaque := strings.Repeat("0f", 8)
	for _, row := range []struct {
		name           string
		entry          SessionEntry
		principal, key string
		want           EntryOwner
	}{
		{"no admission token", SessionEntry{BrokerToken: true}, eve, other, OwnerNone},
		{"an earlier release's token", SessionEntry{AdmissionToken: opaque, BrokerToken: true}, ada, own, OwnerUnnamed},
		{"a token cut short", SessionEntry{AdmissionToken: "a1:0123", BrokerToken: true}, ada, own, OwnerUnnamed},
		{"the principal and the key", SessionEntry{AdmissionToken: keyed, BrokerToken: true}, ada, own, OwnerCaller},
		{"the principal with another key", SessionEntry{AdmissionToken: keyed, BrokerToken: true}, ada, other, OwnerCaller},
		{"the key under another principal", SessionEntry{AdmissionToken: keyed, BrokerToken: true}, eve, own, OwnerCaller},
		{"another principal and another key", SessionEntry{AdmissionToken: keyed, BrokerToken: true}, eve, other, OwnerAnother},
		{"no broker token on a keyed session", SessionEntry{AdmissionToken: keyed, BrokerToken: true}, "", "", OwnerAnother},
		{"another principal, and no key", SessionEntry{AdmissionToken: keyless, BrokerToken: true}, eve, other, OwnerUnkeyed},
		{"no broker token where the token names no key", SessionEntry{AdmissionToken: keyless, BrokerToken: true}, "", "", OwnerUnkeyed},
		{"the first key after an identity's registration", SessionEntry{AdmissionToken: service}, eve, other, OwnerNone},
		{"the first key after a claim marked an identity's registration", SessionEntry{AdmissionToken: service, BrokerToken: true, KeylessAdmission: service}, eve, other, OwnerNone},
		{"another key where the mark is an earlier registration's", SessionEntry{AdmissionToken: keyless, BrokerToken: true, KeylessAdmission: service}, eve, other, OwnerUnkeyed},
		{"the first key after a shared bearer's registration", SessionEntry{AdmissionToken: NewAdmissionToken("", "")}, eve, other, OwnerNone},
		{"the first key after a claim marked that entry", SessionEntry{AdmissionToken: NewAdmissionToken("", ""), BrokerToken: true}, eve, other, OwnerNone},
		{"the shared bearer again", SessionEntry{AdmissionToken: NewAdmissionToken("", ""), BrokerToken: true}, "", "", OwnerCaller},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.entry.OwnerFor(row.principal, row.key); got != row.want {
				t.Errorf("the entry's owner is %s, want %s", names[got], names[row.want])
			}
		})
	}
}

func TestAnEntryNamesAKeyByItsKeyAlone(t *testing.T) {
	t.Parallel()
	const ada, own, other = "person:ada@example.com", "adas-key", "eves-key"
	for _, row := range []struct {
		name  string
		entry SessionEntry
		key   string
		want  bool
	}{
		{"its key", SessionEntry{AdmissionToken: NewAdmissionToken(ada, own)}, own, true},
		{"its key under no principal", SessionEntry{AdmissionToken: NewAdmissionToken("", own)}, own, true},
		{"another key under the same principal", SessionEntry{AdmissionToken: NewAdmissionToken(ada, own)}, other, false},
		{"another key under no principal", SessionEntry{AdmissionToken: NewAdmissionToken("", own)}, other, false},
		{"no key where the token names none", SessionEntry{AdmissionToken: NewAdmissionToken(ada, "")}, "", false},
		{"no admission token", SessionEntry{}, own, false},
		{"an earlier release's token", SessionEntry{AdmissionToken: strings.Repeat("0f", 8)}, own, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.entry.NamesKey(row.key); got != row.want {
				t.Errorf("NamesKey(%q) = %t, want %t", row.key, got, row.want)
			}
		})
	}
}

// TestAClaimKeepsWhetherTheRegistrationHadABrokerToken: a role claim with a broker token marks the
// entry of a session as one of a broker token. Where the registration that it found had none, another
// key may still take the session after it, and after a second claim. Where that registration had one
// whose key an earlier build left out, no other key may.
func TestAClaimKeepsWhetherTheRegistrationHadABrokerToken(t *testing.T) {
	t.Parallel()
	const eve, other = "person:eve@example.com", "eves-key"
	for _, row := range []struct {
		name, sessionID, principal string
		brokerToken                bool
		want                       EntryOwner
	}{
		{"an identity's registration", "ses_claimed_identity", "oidc:a-service", false, OwnerNone},
		{"an earlier build's registration with a key", "ses_claimed_keyless", "person:ada@example.com", true, OwnerUnkeyed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := openBindingRegistry(t, setupNATS(t))
			ctx := testwait.Context(t)
			entry := SessionEntry{MachineID: "edge-a", AdmissionToken: NewAdmissionToken(row.principal, ""), BrokerToken: row.brokerToken}
			if _, err := r.PutWithin(ctx, row.sessionID, entry, nil); err != nil {
				t.Fatalf("register %s: %v", row.sessionID, err)
			}
			for claim := range 2 {
				_, _, registration, err := r.PutClearingGap(ctx, row.sessionID, "edge-a", true)
				if err != nil {
					t.Fatalf("refresh %s for claim %d: %v", row.sessionID, claim+1, err)
				}
				if claimed, err := r.ClaimCredentialWithin(ctx, row.sessionID, registration, TokenProjects{Named: []string{"OSS"}}, true); err != nil || !claimed.Recorded {
					t.Fatalf("record claim %d: %+v, %v", claim+1, claimed, err)
				}
				stored, found, err := r.StoredByWriter(ctx, row.sessionID)
				if err != nil || !found || !stored.BrokerToken {
					t.Fatalf("read %s after claim %d: found %t, broker token %t, %v", row.sessionID, claim+1, found, stored.BrokerToken, err)
				}
				if got := stored.OwnerFor(eve, other); got != row.want {
					t.Errorf("after claim %d the entry's owner for another key is %d, want %d", claim+1, got, row.want)
				}
			}
		})
	}
}
