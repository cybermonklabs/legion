package session

import (
	"strings"
	"testing"
)

func TestAnEntryTellsItsOwnerFromAnotherCaller(t *testing.T) {
	t.Parallel()
	const ada, eve, own, other = "person:ada@example.com", "person:eve@example.com", "adas-key", "eves-key"
	names := map[EntryOwner]string{OwnerNone: "none", OwnerUnnamed: "unnamed", OwnerCaller: "the caller", OwnerUnkeyed: "another without a key", OwnerAnother: "another"}
	keyed, keyless := NewAdmissionToken(ada, own), NewAdmissionToken(ada, "")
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
		{"the first key after an identity's registration", SessionEntry{AdmissionToken: NewAdmissionToken("oidc:a-service", "")}, eve, other, OwnerNone},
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
