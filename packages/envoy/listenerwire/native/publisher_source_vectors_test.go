//go:build natslive

package native_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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
	atLeast(t, "publisher-source vectors", len(vectors.Vectors), 80)
	for _, vector := range vectors.Vectors {
		t.Run(vector.Source+" on "+vector.OriginSubject, func(t *testing.T) {
			if got := native.PublisherSourceAllowed(vector.Source, vector.OriginSubject); got != vector.Allowed {
				t.Errorf("PublisherSourceAllowed(%q, %q) = %t, want %t", vector.Source, vector.OriginSubject, got, vector.Allowed)
			}
		})
	}
}
