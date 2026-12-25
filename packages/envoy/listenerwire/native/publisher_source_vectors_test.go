//go:build natslive

// The publisher-source vectors, packages/contracts/fixtures/envoy-native/publisher-source.json,
// which src/publisher-source.test.ts runs too.

package native_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type publisherSourceVector struct {
	Source        string `json:"source"`
	OriginSubject string `json:"origin_subject"`
	Allowed       bool   `json:"allowed"`
}

// The vectors are written for PublisherSourceTableVersion; each source is allowed from each origin
// subject exactly when its vector says; and each lane of each row allows its source in some vector
// and each row refuses its source in another, so that a row added without vectors of its own fails.
func TestPublisherSourceVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		TableVersion int                     `json:"table_version"`
		Vectors      []publisherSourceVector `json:"vectors"`
	}
	readVectors(t, "publisher-source", &vectors)
	if vectors.TableVersion != native.PublisherSourceTableVersion {
		t.Fatalf("the vectors are written for table version %d, and PublisherSourceTableVersion is %d", vectors.TableVersion, native.PublisherSourceTableVersion)
	}
	atLeast(t, "publisher source vectors", len(vectors.Vectors), 74)
	for _, vector := range vectors.Vectors {
		if got := native.PublisherSourceAllowed(vector.Source, vector.OriginSubject); got != vector.Allowed {
			t.Errorf("PublisherSourceAllowed(%q, %q) = %t, want %t", vector.Source, vector.OriginSubject, got, vector.Allowed)
		}
	}
	for source, prefixes := range native.PublisherSourceLanes {
		if !slices.ContainsFunc(vectors.Vectors, func(v publisherSourceVector) bool { return v.Source == source && !v.Allowed }) {
			t.Errorf("no vector refuses %q", source)
		}
		for _, prefix := range prefixes {
			if !slices.ContainsFunc(vectors.Vectors, func(v publisherSourceVector) bool {
				return v.Source == source && v.Allowed && strings.HasPrefix(v.OriginSubject, prefix)
			}) {
				t.Errorf("no vector allows %q from a subject under %q", source, prefix)
			}
		}
	}
}
