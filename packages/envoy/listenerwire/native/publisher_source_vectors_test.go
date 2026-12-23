//go:build natslive

// The publisher-source vectors, packages/contracts/fixtures/envoy-native/publisher-source.json,
// which src/publisher-source.test.ts runs too.

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The shared vectors are written for this table's version, and each publisher source passes on
// its origin subject exactly when its vector says.
func TestPublisherSourceVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		TableVersion int `json:"table_version"`
		Vectors      []struct {
			Source        string `json:"source"`
			OriginSubject string `json:"origin_subject"`
			Allowed       bool   `json:"allowed"`
		} `json:"vectors"`
	}
	readVectors(t, "publisher-source", &vectors)
	if vectors.TableVersion != native.PublisherSourceTableVersion {
		t.Fatalf("the shared vectors are written for table version %d, want PublisherSourceTableVersion %d", vectors.TableVersion, native.PublisherSourceTableVersion)
	}
	atLeast(t, "publisher-source vectors", len(vectors.Vectors), 33)
	for _, vector := range vectors.Vectors {
		if got := native.PublisherSourceAllowed(vector.Source, vector.OriginSubject); got != vector.Allowed {
			t.Errorf("PublisherSourceAllowed(%q, %q) = %t, want %t", vector.Source, vector.OriginSubject, got, vector.Allowed)
		}
	}
}
