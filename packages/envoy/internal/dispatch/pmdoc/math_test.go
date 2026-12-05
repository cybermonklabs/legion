package pmdoc

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestMathSharedFixtures(t *testing.T) {
	for _, fx := range loadFixtures(t) {
		if !strings.HasPrefix(fx.Name, "math-") {
			continue
		}
		t.Run(fx.Name, func(t *testing.T) {
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Parse(fx.Markdown)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Go math parse differs from browser\ngot: %s\nwant: %s", actual, fx.PMJSON)
			}
			rendered, err := Render(got)
			if err != nil {
				t.Fatal(err)
			}
			again, err := Parse(rendered)
			if err != nil {
				t.Fatal(err)
			}
			if !again.Equal(got) {
				t.Fatalf("render changed math source: %s", rendered)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				shown := ReadForDisplay(fx.Markdown, mode)
				if !shown.Equal(want) {
					t.Fatalf("display mode %v changed shared math fixture", mode)
				}
			}
		})
	}
}

func TestMathSourceSurvivesAdjacentEditsAndStorage(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	fx := fixtureNamed(t, "math-forms")
	want, err := Parse(fx.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	want.Children[0].Children[0].Text += " Adjacent edit."
	doc := crdt.New(crdt.WithClientID(17))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(want) {
		t.Fatal("storage changed formula source")
	}
	markdown, err := Render(stored)
	if err != nil {
		t.Fatal(err)
	}
	read, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !read.Equal(want) {
		t.Fatalf("stored markdown changed formula source: %s", markdown)
	}
}
