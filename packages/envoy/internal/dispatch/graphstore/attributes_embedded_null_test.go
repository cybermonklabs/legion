package graphstore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// embeddedNullLabel is unexported on purpose: encoding/json/v2 promotes the exported fields of an
// embedded struct whose type is unexported, so "label" below is a field of embeddedNullWrapper.
type embeddedNullLabel struct {
	Label string `json:"label"`
}

type embeddedNullWrapper struct {
	embeddedNullLabel
	Other string `json:"other"`
}

type embeddedNullAttributes struct {
	Wrap embeddedNullWrapper `json:"wrap"`
}

func (embeddedNullAttributes) HasSupertag(name string) bool { return name == KindSession }

// A null in a string field promoted from an embedded struct of an unexported type cannot be held
// by the field, so the read refuses it and names its JSON pointer, as it does for every other field.
func TestAReadRefusesANullInAFieldOfAnUnexportedEmbeddedStruct(t *testing.T) {
	t.Run("the field is a field", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		id := insertAttributeNode(t, ctx, database, KindSession, KindSession, `{"wrap":{"label":"held","other":"o"}}`)
		node, held, err := ReadNode[embeddedNullAttributes](ctx, database.Pool, KindSession, id)
		if err != nil || !held {
			t.Fatalf("read the promoted field: held %t, err %v", held, err)
		}
		if got := node.Attributes.(embeddedNullAttributes).Wrap.Label; got != "held" {
			t.Fatalf("promoted label = %q, want %q", got, "held")
		}
	})
	t.Run("a null in it is refused", func(t *testing.T) {
		requireAttributeRefusal[embeddedNullAttributes](t, KindSession, KindSession, `{"wrap":{"label":null}}`, "/wrap/label", false)
	})
}
