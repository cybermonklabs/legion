package pmdoc

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func mathFixtures(t *testing.T) []fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/math-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []fixture
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestMathSharedFixtures(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, fx := range mathFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseForWrite(fx.Markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Go math parse differs from browser\ngot: %s\nwant: %s", actual, fx.PMJSON)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				t.Fatalf("math read-back = %+v, %v", back, err)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(want) {
					t.Fatalf("display mode %v changed shared math fixture", mode)
				}
			}
		})
	}
}

func TestMathNodesAreReadAtNAndCreatedAtNPlusOne(t *testing.T) {
	const n = 15
	for _, row := range []struct{ name, markdown string }{
		{"math_inline", "Before $e^{i\\pi}+\\{a_b*c\\}$ after. Literal \\$z\\$.\n"},
		{"math_block", "$$\n\\sum_{i=1}^{n} a_i\n$$\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			element := Element{Kind: NodeElement, Name: row.name}
			if versions, ok := element.Versions(); !ok || versions != elementVersions(n, n+1) {
				t.Fatalf("%s = %+v, %t; want read %d/create %d", row.name, versions, ok, n, n+1)
			}
			restoreNext, err := UseManifestForTest(manifestAsOf(t, n+1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreNext()
			stored, _, err := ParseWritten(row.markdown, nil)
			if err != nil || !holdsMath(stored) {
				t.Fatalf("N+1 creation = %+v, %v", stored, err)
			}
			restoreNext()
			if err := stored.Validate(); err != nil {
				t.Fatal(err)
			}
			rendered, err := Render(stored)
			if err != nil || rendered != row.markdown {
				t.Fatalf("N rendering = %q, %v; want %q", rendered, err, row.markdown)
			}
			plain, _, err := ParseWritten(row.markdown, nil)
			if err != nil || holdsMath(plain) {
				t.Fatalf("N creates math: %+v, %v", plain, err)
			}
			updated, _, err := ParseWritten("Adjacent edit.\n\n"+row.markdown, stored)
			if err != nil || !holdsMath(updated) {
				t.Fatalf("N replacement lost stored math: %+v, %v", updated, err)
			}
			if row.name == "math_inline" {
				inline, err := ParseInlineHolding("$\\alpha+\\{x_1*y\\}$", NewWriteBudget(), stored)
				if err != nil || len(inline) != 1 || inline[0].Type != row.name || mathSource(inline[0]) != "\\alpha+\\{x_1*y\\}" {
					t.Fatalf("held inline source = %+v, %v", inline, err)
				}
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("N read-back lost math: %+v, %v", back, err)
			}
			restoreOld, err := UseManifestForTest(manifestAsOf(t, n-1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreOld()
			if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
				t.Fatalf("N-1 reads math: %v", err)
			}
		})
	}
}

func TestMathDefaultGrammarMatchesTheBaseFixtures(t *testing.T) {
	for _, fx := range loadFixtures(t) {
		if !strings.HasPrefix(fx.Name, "math-") {
			continue
		}
		got, _, err := ParseWritten(fx.Markdown, nil)
		if err != nil || holdsMath(got) {
			t.Fatalf("default %s = %+v, %v", fx.Name, got, err)
		}
		want, err := FromJSON(fx.PMJSON)
		if err != nil || !got.Equal(want) {
			t.Fatalf("default %s changed its base tree: %v", fx.Name, err)
		}
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
			if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(want) {
				t.Fatalf("default %s display %v changed", fx.Name, mode)
			}
		}
	}
}

func TestMathSourceSurvivesAdjacentEditsAndStorage(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	want, err := Parse(fixtureNamed(t, "math-forms").Markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(17))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	restore()
	want.Children[0].Children[0].Text += " Adjacent edit."
	want.Children[1].Children[1].Children[0].Text += "+z_2"
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Read(fragment)
	if err != nil || !stored.Equal(want) {
		t.Fatalf("storage changed math source: %v", err)
	}
	back, err := ReadBack(stored)
	if err != nil || !back.Equal(want) {
		t.Fatalf("N stored read-back changed source: %v", err)
	}
}

func TestMathMixedStoredNodesSurviveReadBackAndEdits(t *testing.T) {
	const n = 15
	restore, err := UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	legacy, err := Parse("```math\nlegacy \\$5 + $$$\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Children[0].Type != "code_block" {
		t.Fatal("legacy math must remain code")
	}
	allow := CreateStagedForTest()
	native, err := Parse(fixtureNamed(t, "math-fences").Markdown)
	allow()
	if err != nil {
		t.Fatal(err)
	}
	mixed := &Node{Type: "doc", Children: append(legacy.Children, native.Children...)}
	for name, version := range map[string]int{"read": n, "create": n + 1} {
		t.Run(name, func(t *testing.T) {
			restore, err := UseManifestForTest(manifestAsOf(t, version))
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			doc := crdt.New(crdt.WithClientID(18))
			fragment := doc.GetXmlFragment("prosemirror")
			seed := CreateStagedForTest()
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, mixed) })
			seed()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(mixed) {
				t.Fatalf("mixed read-back changed node kinds or source: %v", err)
			}
			markdown, err := Render(stored)
			if err != nil {
				t.Fatal(err)
			}
			replaced, _, err := ParseWritten(markdown, stored)
			if err != nil || !replaced.Equal(stored) {
				t.Fatalf("held replacement changed mixed node kinds or source: %v", err)
			}
			stored.Children[1].Children[0].Text += " Adjacent edit."
			stored.Children[2].Children[0].Text += "+z_2"
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, stored) })
			if err != nil {
				t.Fatal(err)
			}
			back, err = Read(fragment)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("mixed source edit changed storage: %v", err)
			}
			if back.Children[0].Type != "code_block" || mathSource(back.Children[0]) != "legacy \\$5 + $$$" {
				t.Fatal("legacy code was converted or changed")
			}
			back, err = ReadBack(back)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("edited mixed read-back changed source: %v", err)
			}
		})
	}
}
