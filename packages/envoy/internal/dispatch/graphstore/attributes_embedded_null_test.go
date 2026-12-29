package graphstore

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
