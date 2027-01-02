package model

import (
	"reflect"
	"testing"
)

func TestEachMemberOfTheLimitSetSaysWhatItBounds(t *testing.T) {
	t.Parallel()
	for _, field := range reflect.VisibleFields(reflect.TypeFor[DispatchLimitSet]()) {
		if !field.Anonymous && field.Tag.Get("description") == "" {
			t.Errorf("%s has no description, so the API document does not say what it bounds", field.Tag.Get("json"))
		}
	}
}
