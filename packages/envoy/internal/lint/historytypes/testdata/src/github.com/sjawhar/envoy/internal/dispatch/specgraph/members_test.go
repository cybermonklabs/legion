package specgraph

import (
	"reflect"
	"testing"
)

var history History = FixtureHistory{}

var libraryInputTypes = []reflect.Type{
	reflect.TypeFor[Input](),
	reflect.TypeFor[FixtureHistory](),
	reflect.TypeFor[GitHistory](),
	reflect.TypeFor[[]Unit](),
	reflect.TypeOf(ValueHistory{}),
	reflect.TypeFor[*PointerHistory](),
	reflect.TypeFor[[]SliceHistory](),
	reflect.TypeOf(history), // want `^historytypes: an entry of libraryInputTypes the rule cannot read as reflect\.TypeFor\[T\]\(\) or reflect\.TypeOf of a value of a type that is no interface$`
}

// Changed makes TestedHistory a History in the test build alone.
func (TestedHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

// FakeHistory is a test file's History.
type FakeHistory struct{} // allowed: a type a test file declares is not read

// Changed is the paths whose content differs.
func (FakeHistory) Changed(from, to string) ([]string, bool, error) { return nil, true, nil }

func TestTheListNamesTheInputs(t *testing.T) {
	if len(libraryInputTypes) == 0 {
		t.Fatal("no input type")
	}
}
