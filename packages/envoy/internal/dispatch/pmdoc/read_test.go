package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestReadMatchesProseMirrorJSON(t *testing.T) {
	t.Parallel()
	for _, fx := range loadFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
				t.Fatalf("apply browser update: %v", err)
			}
			got, err := Read(doc.GetXmlFragment("prosemirror"))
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

// A plan task written without a staged attribute must not put that attribute into Yjs,
// even as a nil value. The build before the attribute was introduced refuses the key itself. The
// fields of a change request that version 12 reads and version 13 creates are such attributes
// of the fixture's requirements and checks, which version 11 must read.
func TestOlderManifestsReadPlanTaskYjsFixtures(t *testing.T) {
	// Not parallel: it installs the process-wide manifest at each version.
	const name = "requirements-tasks-and-checks"
	for _, fx := range loadFixtures(t) {
		if fx.Name != name {
			continue
		}
		for _, tc := range []struct {
			attribute string
			version   int
		}{{"merges", 10}, {"parent", 6}, {"kind", 11}} {
			t.Run(tc.attribute, func(t *testing.T) {
				restore, err := UseManifestForTest(manifestAsOf(t, tc.version))
				if err != nil {
					t.Fatalf("install manifest at version %d: %v", tc.version, err)
				}
				t.Cleanup(restore)
				doc := crdt.New()
				if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
					t.Fatalf("apply browser update: %v", err)
				}
				if _, err := Read(doc.GetXmlFragment("prosemirror")); err != nil {
					t.Fatalf("version %d reading fixture %s: %v", tc.version, name, err)
				}
			})
		}
		return
	}
	t.Fatalf("missing fixture %s", name)
}
