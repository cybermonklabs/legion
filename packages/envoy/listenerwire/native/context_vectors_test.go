//go:build natslive

// The context-id vectors, packages/contracts/fixtures/envoy-native/context.json, which
// src/envoy-native-context.test.ts runs too.

package native_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// contextVector is one row of context.json. binding_generation is read as a json.Number, since a
// refused row's -1 is no uint64.
type contextVector struct {
	Name              string      `json:"name"`
	SID               string      `json:"sid"`
	Scope             string      `json:"scope"`
	ReadOnly          bool        `json:"read_only"`
	Projects          []string    `json:"projects"`
	Owner             string      `json:"owner"`
	BindingGeneration json.Number `json:"binding_generation"`
	JSON              string      `json:"json"`
	Ctx               string      `json:"ctx"`
}

// contextID is ContextID of the row's authority, refused where its generation is no uint64.
func (row contextVector) contextID() (string, error) {
	generation, err := strconv.ParseUint(row.BindingGeneration.String(), 10, 64)
	if err != nil {
		return "", err
	}
	return native.ContextID(row.SID, native.NewContextAuthority(row.Scope, row.ReadOnly, row.Projects, row.Owner, generation))
}

// Each context id is its vector's, whatever the projects' order or duplicates, and changes with
// read_only, the session, the owner and the generation; the mixed-case and code-point lists sort
// by UTF-8 bytes, never by locale or UTF-16 units; each vector's id is the SHA-256 of the JSON text
// it names; and each refused row's owner or generation is refused, as an authority that
// NewContextAuthority did not make is.
func TestContextIDVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Vectors []contextVector `json:"vectors"`
		Refused []contextVector `json:"refused"`
	}
	readVectors(t, "context", &vectors)
	atLeast(t, "context vectors", len(vectors.Vectors), 13)
	atLeast(t, "refused context vectors", len(vectors.Refused), 5)
	for _, row := range vectors.Vectors {
		got, err := row.contextID()
		if err != nil || got != row.Ctx {
			t.Errorf("%s: ContextID = %q, %v; want %q", row.Name, got, err, row.Ctx)
		}
		if sum := sha256.Sum256([]byte(row.JSON)); hex.EncodeToString(sum[:]) != row.Ctx {
			t.Errorf("%s: the vector's JSON text does not hash to its ctx", row.Name)
		}
		if !native.ValidContextID(got) {
			t.Errorf("%s: ContextID = %q, which ValidContextID refuses", row.Name, got)
		}
	}
	for _, row := range vectors.Refused {
		if got, err := row.contextID(); err == nil {
			t.Errorf("%s: ContextID = %q, want a refusal", row.Name, got)
		}
	}
	if got, err := native.ContextID("ses_a", native.NewContextAuthority("projects", false, []string{"\xff"}, "", 0)); err == nil {
		t.Errorf("ContextID of a project that is not UTF-8 = %q, want a refusal", got)
	}
	if got, err := native.ContextID("ses_a", native.ContextAuthority{}); err == nil {
		t.Errorf("ContextID of the zero ContextAuthority = %q, want a refusal", got)
	}
	if got, err := native.ContextText("ses_a", native.ContextAuthority{}); err == nil {
		t.Errorf("ContextText of the zero ContextAuthority = %q, want a refusal", got)
	}
}
