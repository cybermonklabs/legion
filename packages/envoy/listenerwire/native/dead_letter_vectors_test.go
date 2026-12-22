//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestDeadLetterVectors(t *testing.T) {
	var vectors struct {
		Records []struct {
			Name     string
			Record   json.RawMessage
			JSON     string
			Identity string
		}
		Invalid []struct {
			Name, JSON, Reason string
			Splice             *byteSplice
		}
	}
	readVectors(t, "dead-letter", &vectors)
	identities := make([]string, len(vectors.Records))
	for i, row := range vectors.Records {
		t.Run(row.Name, func(t *testing.T) {
			got, err := native.DecodeDeadLetter([]byte(row.JSON))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := native.EncodeDeadLetter(got)
			if err != nil || string(encoded) != row.JSON {
				t.Fatalf("EncodeDeadLetter = %s, %v; want %s", encoded, err, row.JSON)
			}
			var want, actual any
			if err := json.Unmarshal(row.Record, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &actual); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, want) {
				t.Fatalf("record = %#v; want %#v", actual, want)
			}
			identity, err := native.DeadLetterIdentity(got)
			if err != nil || identity != row.Identity {
				t.Fatalf("DeadLetterIdentity = %q, %v; want %q", identity, err, row.Identity)
			}
			identities[i] = identity
		})
	}
	if identities[2] == identities[3] || identities[2] != identities[4] {
		t.Fatalf("inherited identities collide or repeat changes: %q", identities)
	}
	for _, row := range vectors.Invalid {
		t.Run(row.Name, func(t *testing.T) {
			if got, err := native.DecodeDeadLetter(spliced(row.JSON, row.Splice)); !refusedFor(err, row.Reason) {
				t.Fatalf("DecodeDeadLetter = %+v, %v; want a refusal %s", got, err, row.Reason)
			}
		})
	}
}
