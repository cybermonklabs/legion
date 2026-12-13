//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestCompareStorePreservesCreationTimeRelationships(t *testing.T) {
	t.Parallel()
	store := func(first, second int64) wirerecord.StoreSnapshot {
		snapshot := syntheticStore(syntheticConsumer("first", time.Unix(first, 0), 1, "", 1, 1))
		snapshot.Streams[0].Consumers = append(snapshot.Streams[0].Consumers, syntheticConsumer("second", time.Unix(second, 0), 1, "", 1, 1))
		return snapshot
	}
	before := store(10, 10)
	if differences := wirerecord.CompareStore(before, store(20, 20), store(30, 30), wirerecord.StoreStarts{}); len(differences) != 0 {
		t.Fatalf("consistent creation-time renaming differs: %v", differences)
	}
	for _, row := range []struct {
		name       string
		base, head wirerecord.StoreSnapshot
	}{
		{"one shared creation time split", store(20, 20), store(30, 31)},
		{"two creation times merged", store(20, 21), store(30, 30)},
	} {
		if differences := wirerecord.CompareStore(before, row.base, row.head, wirerecord.StoreStarts{}); len(differences) == 0 {
			t.Errorf("%s compared equal", row.name)
		}
	}
}

func TestCompareStoreKeepsInboxLookingMetadataLiteral(t *testing.T) {
	t.Parallel()
	store := func(created int64, literal string) wirerecord.StoreSnapshot {
		snapshot := syntheticStore(syntheticConsumer("wire-intake", time.Unix(created, 0), 1, "", 1, 1))
		var info map[string]any
		if err := json.Unmarshal(snapshot.Streams[0].Consumers[0].Info, &info); err != nil {
			t.Fatal(err)
		}
		info["config"].(map[string]any)["metadata"] = map[string]any{"protected": "_INBOX." + literal}
		encoded, err := json.Marshal(info)
		if err != nil {
			t.Fatal(err)
		}
		snapshot.Streams[0].Consumers[0].Info = encoded
		return snapshot
	}
	before := store(10, "Protected")
	if differences := wirerecord.CompareStore(before, store(20, "Protected"), store(30, "Changed"), wirerecord.StoreStarts{}); len(differences) == 0 {
		t.Fatal("a protected metadata literal was renamed as an inbox")
	}
}

func TestCompareTerminatesOnRepeatedCandidatesAndALateIDConflict(t *testing.T) {
	t.Parallel()
	capture := func(first, second string) wirerecord.Capture {
		operations := make([]wirerecord.Operation, 0, 23)
		for range 11 {
			operations = append(operations, wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: "wire.no-tokens", Payload: "constant"})
		}
		for range 12 {
			operations = append(operations, wirerecord.Operation{Direction: "client", Verb: "PUB", Subject: "wire.ids", Payload: `{"first":"` + first + `","second":"` + second + `"}`})
		}
		return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"program": operations}}
	}
	const a = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const b = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const c = "cccccccccccccccccccccccccccccccc"
	if differences := wirerecord.Compare(capture(a, a), capture(b, c), wirerecord.Deltas{}); len(differences) == 0 {
		t.Fatal("a late id conflict compared equal")
	}
}
