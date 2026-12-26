//go:build natslive

package native_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestContextIDVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Vectors []struct {
			Name              string   `json:"name"`
			SID               string   `json:"sid"`
			Scope             string   `json:"scope"`
			ReadOnly          bool     `json:"read_only"`
			Projects          []string `json:"projects"`
			Owner             string   `json:"owner"`
			BindingGeneration uint64   `json:"binding_generation"`
			JSON              string   `json:"json"`
			Ctx               string   `json:"ctx"`
		} `json:"vectors"`
	}
	readVectors(t, "context", &vectors)
	atLeast(t, "context vectors", len(vectors.Vectors), 9)
	for _, row := range vectors.Vectors {
		got, err := native.ContextID(row.SID, row.Scope, row.ReadOnly, row.Projects, row.Owner, row.BindingGeneration)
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
	if got, err := native.ContextID("ses_a", "projects", false, []string{"\xff"}, "", 0); err == nil {
		t.Errorf("ContextID of a project that is not UTF-8 = %q, want a refusal", got)
	}
	if _, err := native.ContextID("ses_a", "named", false, nil, "", native.JSONSequenceMax+1); err == nil {
		t.Error("an inexact binding generation was accepted")
	}
}
