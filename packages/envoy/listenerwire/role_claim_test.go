package listenerwire_test

//ci:reads packages/contracts/fixtures/role-claim.json TestRoleClaimVectorsDecodeAsInTypeScript decodes every request and answer packages/contracts/src/role-claim.test.ts decodes (os.ReadFile, ../../contracts/fixtures)

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

type roleClaimVector struct {
	Name    string          `json:"name"`
	JSON    string          `json:"json"`
	Decoded json.RawMessage `json:"decoded"`
	Refused bool            `json:"refused"`
	Written bool            `json:"written"`
	Splice  *struct {
		At    string `json:"at"`
		Bytes []byte `json:"bytes"`
	} `json:"splice"`
}

// Every request and answer of role-claim.json, which src/role-claim.test.ts decodes with the zod
// schemas the Go types are generated from, gets the same verdict here: a refused body is refused,
// and any other decodes to the row's value, read back through the type's encoder, whose text for a
// row a writer writes is the row's own. So a missing handled_position, expiry_floor or
// retry_after_ms that decoded as 0, a missing client_instance_id that decoded as the empty-id
// holder, or an answer encoded without its reason or its effect_unknown, fails its row.
func TestRoleClaimVectorsDecodeAsInTypeScript(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../contracts/fixtures/role-claim.json")
	if err != nil {
		t.Fatalf("read the role claim vectors: %v", err)
	}
	var fixture struct {
		Requests []roleClaimVector `json:"requests"`
		Answers  []roleClaimVector `json:"answers"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the role claim vectors: %v", err)
	}
	requireRoleClaimVerdicts(t, "request", fixture.Requests, listenerwire.DecodeRoleClaimRequest, listenerwire.EncodeRoleClaimRequest)
	requireRoleClaimVerdicts(t, "answer", fixture.Answers, listenerwire.DecodeRoleClaimAnswer, listenerwire.EncodeRoleClaimAnswer)
}

func requireRoleClaimVerdicts[T any](t *testing.T, kind string, vectors []roleClaimVector, decode func([]byte) (T, error), encode func(T) ([]byte, error)) {
	t.Helper()
	refused, decoded := 0, 0
	unwritten := map[string]bool{}
	for _, vector := range vectors {
		body := []byte(vector.JSON)
		if vector.Splice != nil {
			body = bytes.Replace(body, []byte(vector.Splice.At), vector.Splice.Bytes, 1)
		}
		got, err := decode(body)
		if vector.Refused {
			refused++
			if err == nil {
				t.Errorf("the %s %q decodes as %+v, want it refused, as TypeScript refuses it", kind, vector.Name, got)
			}
			continue
		}
		decoded++
		if vector.Decoded == nil {
			t.Fatalf("the %s %q names neither its decoded value nor refused", kind, vector.Name)
		}
		if err != nil {
			t.Errorf("the %s %q is refused: %v; want it decoded, as TypeScript decodes it", kind, vector.Name, err)
			continue
		}
		encoded, err := encode(got)
		if err != nil {
			t.Fatalf("encode the %s %q: %v", kind, vector.Name, err)
		}
		form := reflect.TypeOf(got).Name()
		if vector.Written {
			unwritten[form] = false
			if string(encoded) != vector.JSON {
				t.Errorf("the %s %q is written as %s, want its exact text %s", kind, vector.Name, encoded, vector.JSON)
			}
		} else if _, seen := unwritten[form]; !seen {
			unwritten[form] = true
		}
		if !sameJSON(t, encoded, vector.Decoded) {
			t.Errorf("the %s %q decodes as %s, want %s, as TypeScript decodes it", kind, vector.Name, encoded, vector.Decoded)
		}
	}
	if refused == 0 || decoded == 0 {
		t.Fatalf("role-claim.json holds %d %ss that decode and %d that are refused, want some of each", decoded, kind, refused)
	}
	for form, missing := range unwritten {
		if missing {
			t.Errorf("no row of role-claim.json is the exact text of a %s", form)
		}
	}
}

// A writer that leaves out what a reader needs is told so, and writes nothing.
func TestARoleClaimNoReaderTakesIsNotEncoded(t *testing.T) {
	t.Parallel()
	holder := listenerwire.RoleClaimHolder{Session: "ses_infra_holder"}
	for name, answer := range map[string]listenerwire.RoleClaimAnswer{
		"no answer":                       nil,
		"a pointer to no grant":           (*listenerwire.RoleClaimGrant)(nil),
		"a grant whose projects are nil":  listenerwire.RoleClaimGrant{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeGranted, Holder: holder, HolderGeneration: 1},
		"a grant with another outcome":    listenerwire.RoleClaimGrant{Protocol: listenerwire.RoleClaimProtocol, Outcome: "grant", Holder: holder, HolderGeneration: 1, Projects: map[string]listenerwire.RoleClaimProject{}},
		"a refusal with no reason":        listenerwire.RoleClaimRefusal{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeRefused},
		"an unavailable with no interval": listenerwire.RoleClaimUnavailable{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeUnavailable},
	} {
		if raw, err := listenerwire.EncodeRoleClaimAnswer(answer); err == nil {
			t.Errorf("%s is encoded as %s, want an error", name, raw)
		}
	}
	for _, id := range []string{"", "x\xff"} {
		if raw, err := listenerwire.EncodeRoleClaimRequest(listenerwire.RoleClaimRequest{Protocol: listenerwire.RoleClaimProtocol, ControlID: id, Role: "controller"}); err == nil {
			t.Errorf("a claim of the control id %q is encoded as %s, want an error", id, raw)
		}
	}
}

// A pointer to an answer's form is an answer too, and is written as the form is.
func TestAPointerToARoleClaimAnswerIsWrittenAsTheAnswer(t *testing.T) {
	t.Parallel()
	reason := "role_move_failed"
	grant := listenerwire.RoleClaimGrant{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeGranted, Holder: listenerwire.RoleClaimHolder{Session: "ses_infra_holder"}, HolderGeneration: 1, Projects: map[string]listenerwire.RoleClaimProject{"INFRA": {HandledPosition: 4}}}
	refusal := listenerwire.RoleClaimRefusal{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeRefused, Reason: listenerwire.RoleClaimHeldByAnotherProcess}
	unavailable := listenerwire.RoleClaimUnavailable{Protocol: listenerwire.RoleClaimProtocol, Outcome: listenerwire.RoleClaimOutcomeUnavailable, RetryAfterMs: 1000, Reason: &reason}
	for _, forms := range [][2]listenerwire.RoleClaimAnswer{{grant, &grant}, {refusal, &refusal}, {unavailable, &unavailable}} {
		want, err := listenerwire.EncodeRoleClaimAnswer(forms[0])
		if err != nil {
			t.Fatalf("encode a %T: %v", forms[0], err)
		}
		if got, err := listenerwire.EncodeRoleClaimAnswer(forms[1]); err != nil || !bytes.Equal(got, want) {
			t.Errorf("a %T is encoded as %s, %v; want %s", forms[1], got, err, want)
		}
	}
	refusal.Reason = "x\xff"
	if raw, err := listenerwire.EncodeRoleClaimAnswer(&refusal); err == nil {
		t.Errorf("a pointer to a refusal for the reason %q is encoded as %s, want an error", refusal.Reason, raw)
	}
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	read := func(raw []byte) any {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read %s: %v", raw, err)
		}
		return value
	}
	return reflect.DeepEqual(read(a), read(b))
}
