package humadoc

import (
	"slices"
	"testing"
)

func TestAPlaceWhereThePartsMayDifferStatesItsReason(t *testing.T) {
	t.Parallel()
	places := placesOf("Actor/properties/id Huma bounds the length\n\n  WriteRecipients/required the emitter sorts it\n")
	if want := []string{"Actor/properties/id", "WriteRecipients/required"}; !slices.Equal(places, want) {
		t.Errorf("the places are %q, want %q", places, want)
	}
	defer func() {
		if recover() == nil {
			t.Error("a place with no reason was taken")
		}
	}()
	placesOf("Actor/properties/id\n")
}
