package listenerwire_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// A vacant lease - a lease answer whose holder is null, with its epoch pair and its serving side -
// and a no-lease answer are two answers: each text decodes to its own result, neither read equals
// the other, and each read encodes back to its own text, never to the other's.
//
// It fails if the encoder writes a vacant lease as no_lease, or if the decoder reads a null holder
// as no lease.
func TestRoleReadWireDistinguishesNoLeaseFromVacantLease(t *testing.T) {
	t.Parallel()
	const noLeaseText = `{"protocol":1,"result":"no_lease"}`
	noLease, err := native.DecodeRoleLeaseRead([]byte(noLeaseText))
	if err != nil {
		t.Fatalf("the no-lease answer is refused: %v", err)
	}
	if want := (native.RoleLeaseRead{Result: native.LeaseResultNoLease}); !noLease.Equal(want) {
		t.Errorf("the no-lease answer decodes as %s, want %s", leaseReadText(noLease), leaseReadText(want))
	}
	requireLeaseReadText(t, "the no-lease answer", noLease, noLeaseText)

	for _, vacant := range []struct {
		name, text string
		want       native.RoleLeaseRead
	}{
		{
			"the vacant lease the role service serves",
			`{"protocol":1,"result":"lease","holder":null,"holder_generation":2,"holder_epoch":8,"serving_side":"role_service"}`,
			native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: 2, HolderEpoch: 8, ServingSide: native.ServingRoleService},
		},
		{
			"the vacant lease the listener serves",
			`{"protocol":1,"result":"lease","holder":null,"holder_generation":5,"holder_epoch":1794992400000041,"serving_side":"listener"}`,
			native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: 5, HolderEpoch: 1794992400000041, ServingSide: native.ServingListener},
		},
	} {
		requireLeaseReadText(t, vacant.name, vacant.want, vacant.text)
		read, err := native.DecodeRoleLeaseRead([]byte(vacant.text))
		if err != nil {
			t.Errorf("%s is refused: %v", vacant.name, err)
			continue
		}
		if read.Result == native.LeaseResultNoLease || read.Equal(noLease) || noLease.Equal(read) {
			t.Errorf("%s decodes as the no-lease answer: %s", vacant.name, leaseReadText(read))
			continue
		}
		if !read.Equal(vacant.want) {
			t.Errorf("%s decodes as %s, want %s", vacant.name, leaseReadText(read), leaseReadText(vacant.want))
		}
	}
}

// A lease answer keeps its holder's session, client instance id (the process its presence names,
// "" for the session's connections that sent no instance id) and holder state, its holder
// generation and epoch, and its serving side, for each holder state on both sides: each field the
// text holds is the decoded read's, and the read encodes back to that text. A lease read request
// keeps its role and its project, the project-less one included, and encodes back to its text.
//
// It fails if the decoder drops holder_state or holder_generation, or swaps the pair.
func TestRoleReadWireCarriesHolderStatePairAndSide(t *testing.T) {
	t.Parallel()
	const session = "ses_holder"
	var generation, epoch uint64 = 0, 1794992400000000
	for _, state := range []native.HolderState{native.HolderLive, native.HolderUnresponsive, native.HolderGone} {
		for _, side := range []native.ServingSide{native.ServingListener, native.ServingRoleService} {
			for _, instance := range []string{"0f1e2d3c4b5a69788796a5b4c3d2e1f0", ""} {
				generation++
				epoch++
				name := fmt.Sprintf("the lease a %s holder holds through client instance %q, served by %s", state, instance, side)
				text := fmt.Sprintf(`{"protocol":1,"result":"lease","holder":{"session":%q,"client_instance_id":%q,"holder_state":%q},`+
					`"holder_generation":%d,"holder_epoch":%d,"serving_side":%q}`, session, instance, state, generation, epoch, side)
				read, err := native.DecodeRoleLeaseRead([]byte(text))
				if err != nil {
					t.Errorf("%s is refused: %v", name, err)
					continue
				}
				if read.Result != native.LeaseResultLease {
					t.Errorf("%s decodes result %q, want %q", name, read.Result, native.LeaseResultLease)
				}
				if h := read.Holder; h == nil {
					t.Errorf("%s decodes no holder", name)
				} else if h.Session != session || h.ClientInstanceID != instance || h.HolderState != state {
					t.Errorf("%s decodes holder %+v, want session %s, client instance %q and holder state %s", name, *h, session, instance, state)
				}
				if read.HolderGeneration != generation || read.HolderEpoch != epoch {
					t.Errorf("%s decodes holder generation %d and epoch %d, want %d and %d", name, read.HolderGeneration, read.HolderEpoch, generation, epoch)
				}
				if read.ServingSide != side {
					t.Errorf("%s decodes serving side %q, want %q", name, read.ServingSide, side)
				}
				requireLeaseReadText(t, name, read, text)
			}
		}
	}

	for _, want := range []native.RoleLeaseReadRequest{
		{Role: "legion-infra-controller", Project: "INFRA"},
		{Role: "lead", Project: "_"},
	} {
		text := fmt.Sprintf(`{"protocol":1,"role":%q,"project":%q}`, want.Role, want.Project)
		request, err := native.DecodeRoleLeaseReadRequest([]byte(text))
		if err != nil {
			t.Errorf("the request %s is refused: %v", text, err)
			continue
		}
		if request.Role != want.Role || request.Project != want.Project {
			t.Errorf("the request %s decodes role %q and project %q, want %q and %q", text, request.Role, request.Project, want.Role, want.Project)
		}
		if encoded, err := native.EncodeRoleLeaseReadRequest(request); err != nil || string(encoded) != text {
			t.Errorf("the request %s encodes back as %s (%v)", text, encoded, err)
		}
	}
}

// Each incomplete or malformed answer is refused, and none decodes as no_lease: a missing or
// unknown result discriminator, a partial epoch pair on either side, a missing or malformed holder
// state, a missing holder field (client_instance_id among them), malformed lease data, a no_lease
// answer that carries a lease's fields, and text that is no answer at all. The encoder likewise
// refuses a read with no result, a holder with no holder state and a lease with no serving side.
//
// It fails if the decoder takes an incomplete lease answer as no_lease, or reads a holder with no
// client_instance_id as the empty-id holder.
func TestRoleReadWireRefusesIncompleteAnswers(t *testing.T) {
	t.Parallel()
	const (
		held    = `"holder":{"session":"ses_holder","client_instance_id":"0f1e2d3c4b5a69788796a5b4c3d2e1f0","holder_state":"live"}`
		pair    = `"holder_generation":2,"holder_epoch":7`
		service = `"serving_side":"role_service"`
	)
	holderWith := func(fields string) string {
		return `{"protocol":1,"result":"lease","holder":{` + fields + `},` + pair + `,` + service + `}`
	}
	for _, refused := range []struct{ name, text string }{
		{"no result", `{"protocol":1}`},
		{"a vacant lease's fields with no result", `{"protocol":1,"holder":null,` + pair + `,` + service + `}`},
		{"a held lease's fields with no result", `{"protocol":1,` + held + `,` + pair + `,` + service + `}`},
		{"a result written as null", `{"protocol":1,"result":null}`},
		{"an empty result", `{"protocol":1,"result":""}`},
		{"a result that names a failed read", `{"protocol":1,"result":"error"}`},
		{"a lease kind for a result", `{"protocol":1,"result":"vacant","holder":null,` + pair + `,` + service + `}`},

		{"a role service's lease with no holder_generation", `{"protocol":1,"result":"lease",` + held + `,"holder_epoch":7,` + service + `}`},
		{"a listener's lease with no holder_generation", `{"protocol":1,"result":"lease",` + held + `,"holder_epoch":7,"serving_side":"listener"}`},
		{"a role service's lease with no holder_epoch", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":2,` + service + `}`},
		{"a vacant lease with no holder_generation", `{"protocol":1,"result":"lease","holder":null,"holder_epoch":8,` + service + `}`},
		{"a vacant lease with no holder_epoch", `{"protocol":1,"result":"lease","holder":null,"holder_generation":2,"serving_side":"listener"}`},
		{"a lease with no epoch pair", `{"protocol":1,"result":"lease",` + held + `,` + service + `}`},
		{"a holder_generation written as null", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":null,"holder_epoch":7,` + service + `}`},

		{"a holder with no holder_state", holderWith(`"session":"ses_holder","client_instance_id":"0f1e2d3c4b5a69788796a5b4c3d2e1f0"`)},
		{"a holder_state written as null", holderWith(`"session":"ses_holder","client_instance_id":"","holder_state":null`)},
		{"an empty holder_state", holderWith(`"session":"ses_holder","client_instance_id":"","holder_state":""`)},
		{"an unknown holder_state", holderWith(`"session":"ses_holder","client_instance_id":"","holder_state":"dead"`)},
		{"a holder_state in another case", holderWith(`"session":"ses_holder","client_instance_id":"","holder_state":"Live"`)},
		{"a holder_state written as a number", holderWith(`"session":"ses_holder","client_instance_id":"","holder_state":1`)},
		{"a holder state beside a vacant lease's null holder", `{"protocol":1,"result":"lease","holder":null,"holder_state":"gone",` + pair + `,` + service + `}`},

		{"a lease with no holder field", `{"protocol":1,"result":"lease",` + pair + `,` + service + `}`},
		{"a holder with no session", holderWith(`"client_instance_id":"0f1e2d3c4b5a69788796a5b4c3d2e1f0","holder_state":"live"`)},
		{"a holder with no client_instance_id", holderWith(`"session":"ses_holder","holder_state":"live"`)},
		{"an empty holder", holderWith(``)},

		{"a holder written as a session id", `{"protocol":1,"result":"lease","holder":"ses_holder",` + pair + `,` + service + `}`},
		{"a holder written as a list", `{"protocol":1,"result":"lease","holder":["ses_holder","","live"],` + pair + `,` + service + `}`},
		{"a holder whose session is no session id", holderWith(`"session":"ses.holder","client_instance_id":"","holder_state":"live"`)},
		{"a client_instance_id written as null", holderWith(`"session":"ses_holder","client_instance_id":null,"holder_state":"live"`)},
		{"a negative holder_generation", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":-1,"holder_epoch":7,` + service + `}`},
		{"a fractional holder_epoch", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":2,"holder_epoch":7.5,` + service + `}`},
		{"a holder_epoch past the largest JSON sequence", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":2,"holder_epoch":9007199254740992,` + service + `}`},
		{"a holder_generation written as text", `{"protocol":1,"result":"lease",` + held + `,"holder_generation":"2","holder_epoch":7,` + service + `}`},
		{"a lease with no serving_side", `{"protocol":1,"result":"lease",` + held + `,` + pair + `}`},
		{"an unknown serving_side", `{"protocol":1,"result":"lease",` + held + `,` + pair + `,"serving_side":"daemon"}`},
		{"a lease with an unknown field", `{"protocol":1,"result":"lease","holder":null,` + pair + `,` + service + `,"note":"x"}`},

		{"a no_lease answer carrying a holder", `{"protocol":1,"result":"no_lease",` + held + `}`},
		{"a no_lease answer carrying a null holder", `{"protocol":1,"result":"no_lease","holder":null}`},
		{"a no_lease answer carrying an epoch pair", `{"protocol":1,"result":"no_lease",` + pair + `}`},
		{"a no_lease answer carrying a serving side", `{"protocol":1,"result":"no_lease",` + service + `}`},

		{"no protocol", `{"result":"no_lease"}`},
		{"another protocol", `{"protocol":2,"result":"no_lease"}`},
		{"not an object", `["no_lease"]`},
		{"not JSON", `no lease`},
		{"no text", ``},
	} {
		read, err := native.DecodeRoleLeaseRead([]byte(refused.text))
		if read.Result == native.LeaseResultNoLease {
			t.Errorf("%s decodes as no_lease (error %v), want it refused", refused.name, err)
		} else if err == nil {
			t.Errorf("%s decodes as %s, want it refused", refused.name, leaseReadText(read))
		}
	}

	for _, refused := range []struct {
		name string
		read native.RoleLeaseRead
	}{
		{"a read with no result", native.RoleLeaseRead{}},
		{"a holder with no holder state", native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: "ses_holder"}, HolderGeneration: 2, HolderEpoch: 7, ServingSide: native.ServingRoleService}},
		{"a vacant lease with no serving side", native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: 2, HolderEpoch: 8}},
	} {
		if encoded, err := native.EncodeRoleLeaseRead(refused.read); err == nil {
			t.Errorf("EncodeRoleLeaseRead of %s = %s, want a refusal", refused.name, encoded)
		}
	}
}

// requireLeaseReadText fails unless read encodes to text.
func requireLeaseReadText(t *testing.T, name string, read native.RoleLeaseRead, text string) {
	t.Helper()
	encoded, err := native.EncodeRoleLeaseRead(read)
	if err != nil {
		t.Errorf("%s does not encode: %v", name, err)
	} else if string(encoded) != text {
		t.Errorf("%s encodes as\n%s\nwant\n%s", name, encoded, text)
	}
}

// leaseReadText is r as a failure names it, with its holder's fields rather than its pointer.
func leaseReadText(r native.RoleLeaseRead) string {
	holder := "null"
	if r.Holder != nil {
		holder = fmt.Sprintf("%+v", *r.Holder)
	}
	return fmt.Sprintf("{Result:%q Holder:%s HolderGeneration:%d HolderEpoch:%d ServingSide:%q}",
		r.Result, holder, r.HolderGeneration, r.HolderEpoch, r.ServingSide)
}
