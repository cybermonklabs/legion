package specgraph

import (
	"reflect"
	"testing"
)

var libraryInputTypes = []reflect.Type{reflect.TypeFor[Input]()}

func TestTheListNamesTheInputs(t *testing.T) {
	if len(libraryInputTypes) == 0 {
		t.Fatal("no input type")
	}
}
