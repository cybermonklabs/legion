//go:build natslive

package store

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// sourceVectorsFile is contextstate's shared vectors of Nats-Stream-Source values, which the Bazel
// target holds through //packages/envoy/internal/contextstate:source_origin_vectors, at the same
// path from this package's directory as from the module's.
const sourceVectorsFile = "../../contextstate/testdata/source_origin.json"

// vectorBucket is a ContextBucket whose source names prefix, and which holds no value.
type vectorBucket struct{ prefix string }

func (vectorBucket) Value(context.Context, string, uint64) ([]byte, bool, error) {
	return nil, false, nil
}

func (b vectorBucket) SourcePrefix(context.Context) (string, error) { return b.prefix, nil }

func (vectorBucket) SourceEpoch(context.Context) (uint64, error) { return 2, nil }

// Each of contextstate's shared vectors reads through the adapter's head reading as
// contextstate.ReadSourceOrigin reads it, under the prefix the vector's source names: a value the
// reader refuses is no record, one through no consumer is no record, since every head comes through
// an epoch's durable, and one through a consumer is a record at its revision of the epoch whose
// durable the vectors' hashes name.
func TestEverySharedSourceVectorReadsThroughTheHeadAdapter(t *testing.T) {
	data, err := os.ReadFile(sourceVectorsFile)
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Stream string `json:"stream"`
		Hashes []struct {
			Name string `json:"name"`
			Hash string `json:"hash"`
		} `json:"hashes"`
		Cases []struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			APIPrefix string `json:"api_prefix"`
			Origin    *struct {
				Revision     uint64 `json:"revision"`
				ConsumerHash string `json:"consumer_hash"`
			} `json:"origin"`
			Refused bool `json:"refused"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatalf("decode %s: %v", sourceVectorsFile, err)
	}
	if vectors.Stream != ContextRecordsStream || len(vectors.Cases) == 0 {
		t.Fatalf("%s names stream %q and %d cases; want %s and some", sourceVectorsFile, vectors.Stream, len(vectors.Cases), ContextRecordsStream)
	}
	epochs := map[string]uint64{}
	for _, hash := range vectors.Hashes {
		for epoch := uint64(1); epoch <= 2; epoch++ {
			if hash.Name == ContextHeadsConsumer(epoch) {
				epochs[hash.Hash] = epoch
			}
		}
	}
	if len(epochs) != 2 {
		t.Fatalf("%s names the hashes of %d of the first two epochs' consumers, want both: %+v", sourceVectorsFile, len(epochs), vectors.Hashes)
	}
	for _, c := range vectors.Cases {
		t.Run(c.Name, func(t *testing.T) {
			h := NewHeadRecords(vectorBucket{prefix: c.APIPrefix}, 2)
			at, ok, err := h.sourced(t.Context(), map[string][]string{streamSourceHeader: {c.Value}})
			if err != nil {
				t.Fatalf("read %q under %q: %v", c.Value, c.APIPrefix, err)
			}
			switch {
			case c.Refused, c.Origin.ConsumerHash == "":
				if ok {
					t.Fatalf("read %q under %q as %+v, want no record", c.Value, c.APIPrefix, at)
				}
			default:
				if want := (SourcedHead{Epoch: epochs[c.Origin.ConsumerHash], Revision: c.Origin.Revision}); !ok || at != want {
					t.Fatalf("read %q under %q as %+v, %v; want the record %+v", c.Value, c.APIPrefix, at, ok, want)
				}
			}
		})
	}
}
