package uploadtest_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

func TestDiffer(t *testing.T) {
	if os.Getenv("STORED") == "" {
		t.Skip()
	}
	stored := readStored(t, os.Getenv("STORED"))
	want, _, err := readWhole(stored.tree, os.Getenv("UPLOADED"))
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := stored.readParts(os.Getenv("UPLOADED"), uploadtest.Footnotes)
	if err != nil {
		t.Fatal(err)
	}
	for index := range want.Children {
		if index >= len(got.Children) || !want.Children[index].Equal(got.Children[index]) {
			a, _ := json.Marshal(want.Children[index])
			b, _ := json.Marshal(got.Children[min(index, len(got.Children)-1)])
			t.Logf("%d\nwant %s\ngot  %s", index, a, b)
		}
	}
}
