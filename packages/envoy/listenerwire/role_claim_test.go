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

// roleClaimVector is one row of packages/contracts/fixtures/role-claim.json: a body, and the value
// it decodes to or Refused.
type roleClaimVector struct {
	Name    string          `json:"name"`
	JSON    string          `json:"json"`
	Decoded json.RawMessage `json:"decoded"`
	Refused bool            `json:"refused"`
}

// Every request and answer of role-claim.json, which src/role-claim.test.ts decodes with the zod
// schemas the Go types are generated from, gets the same verdict here: a refused body is refused,
// and any other decodes to the row's value, read back through encoding/json. So a missing
// handled_position or expiry_floor that decoded as 0, or a missing client_instance_id that
// decoded as the empty-id holder, fails its row.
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
	requireRoleClaimVerdicts(t, "request", fixture.Requests, func(body []byte) (any, error) {
		return listenerwire.DecodeRoleClaimRequest(body)
	})
	requireRoleClaimVerdicts(t, "answer", fixture.Answers, func(body []byte) (any, error) {
		return listenerwire.DecodeRoleClaimAnswer(body)
	})
}

// requireRoleClaimVerdicts fails each vector of kind that decode does not read as the row says.
func requireRoleClaimVerdicts(t *testing.T, kind string, vectors []roleClaimVector, decode func([]byte) (any, error)) {
	t.Helper()
	refused, decoded := 0, 0
	for _, vector := range vectors {
		got, err := decode([]byte(vector.JSON))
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
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("encode the %s %q: %v", kind, vector.Name, err)
		}
		if !sameJSON(t, encoded, vector.Decoded) {
			t.Errorf("the %s %q decodes as %s, want %s, as TypeScript decodes it", kind, vector.Name, encoded, vector.Decoded)
		}
	}
	if refused == 0 || decoded == 0 {
		t.Fatalf("role-claim.json holds %d %ss that decode and %d that are refused, want some of each", decoded, kind, refused)
	}
}

// sameJSON reports whether a and b are one JSON value, numbers compared as written.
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
