package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

func readFixtureUpdate(t *testing.T, fx fixture) (*Node, error) {
	t.Helper()
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
		t.Fatalf("apply the browser update of fixture %s: %v", fx.Name, err)
	}
	return Read(doc.GetXmlFragment("prosemirror"))
}

func TestReadMatchesProseMirrorJSON(t *testing.T) {
	t.Parallel()
	for _, fx := range append(loadFixtures(t), loadFixtureFile(t, "plan-with-pull-request.json")...) {
		t.Run(fx.Name, func(t *testing.T) {
			got, err := readFixtureUpdate(t, fx)
			if err != nil {
				t.Fatal(err)
			}
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			if !got.EqualWithBlockIDs(want) {
				g, _ := got.JSON()
				t.Fatalf("Read() differs from browser JSON\n got: %s\nwant: %s", g, fx.PMJSON)
			}
		})
	}
}
