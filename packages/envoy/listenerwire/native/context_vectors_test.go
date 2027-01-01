//go:build natslive

package native_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type contextVector struct {
	Name              string      `json:"name"`
	SID               string      `json:"sid"`
	Scope             string      `json:"scope"`
	ReadOnly          bool        `json:"read_only"`
	Projects          []string    `json:"projects"`
	Owner             string      `json:"owner"`
	BindingGeneration json.Number `json:"binding_generation"`
	OnBehalfOf        string      `json:"on_behalf_of"`
	Member            string      `json:"member"`
	JSON              string      `json:"json"`
	Ctx               string      `json:"ctx"`
}

func (row contextVector) contextID() (string, error) {
	generation, err := strconv.ParseUint(row.BindingGeneration.String(), 10, 64)
	if err != nil {
		return "", err
	}
	return native.ContextID(row.SID, native.NewContextAuthority(row.Scope, row.ReadOnly, row.Projects, row.Owner, generation, row.OnBehalfOf, row.Member))
}

func TestContextIDVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Vectors []contextVector `json:"vectors"`
		Refused []contextVector `json:"refused"`
	}
	readVectors(t, "context", &vectors)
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
		got, err := row.contextID()
		if err == nil {
			t.Errorf("%s: ContextID = %q, want a refusal", row.Name, got)
			continue
		}
		for _, text := range []string{row.Owner, row.OnBehalfOf, row.Member} {
			if text != "" && strings.Contains(err.Error(), text) {
				t.Errorf("%s: the refusal %q quotes the text that it refuses", row.Name, err)
			}
		}
	}
	if got, err := native.ContextID("ses_a", native.NewContextAuthority("projects", false, []string{"\xff"}, "", 0, "person:alex@example.com", "")); err == nil {
		t.Errorf("ContextID of a project that is not UTF-8 = %q, want a refusal", got)
	}
	if got, err := native.ContextID("ses_a", native.ContextAuthority{}); err == nil {
		t.Errorf("ContextID of the zero ContextAuthority = %q, want a refusal", got)
	}
	if got, err := native.ContextText("ses_a", native.ContextAuthority{}); err == nil {
		t.Errorf("ContextText of the zero ContextAuthority = %q, want a refusal", got)
	}
}
