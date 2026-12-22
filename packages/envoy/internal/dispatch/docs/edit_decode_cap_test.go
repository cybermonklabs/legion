package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An edit near the decode cap is taken where the base, the build before linked images, takes it.
// This build writes every image element with its `link` and `linkTitle`, "" where the image has
// none and a linked image's link as its value: two items an element the base writes without. So
// an edit whose images take a history just under the cap past it in this build's form, and leave it
// within the cap in the base's form, runs again in the base's form and is taken, as the base takes
// it: its picture elements hold neither key in the stored history, and a linked image is stored
// without its link, as the base stores it. Below the cap the same edits keep this build's form: the
// "" of both keys, and the link. An edit whose pictures pass the cap in the base's form too is
// stored as a fresh history where no room of the document may be open, as the base stores it
// (rebuildUpload).
//
// The history is built as TestAnUploadPastTheDecodeCapRebuildsTheDocument builds its own, versions
// of 4,096 paragraphs written each over the last, to within the room of one version past margin
// under the cap. Each edit inserts one paragraph of pictures, each picture the element and its
// attributes: four items in the base's form, six in this build's. The near edits take a fifth of
// the room left: in the base's form four fifths of it, in this build's six fifths. A build that
// wrote every write in this build's form alone refused both near edits at the cap.
//
//nolint:paralleltest // it holds a history of a million items in two documents (TestAnUploadPastTheDecodeCapRebuildsTheDocument measured what one costs).
func TestAnEditNearTheDecodeCapIsTakenWhereTheBaseTakesIt(t *testing.T) {
	service, pictures := newTestService(t)
	service.settle = time.Hour
	linked := createIssueDocument(t, service.store, 1, "# First")
	below := createIssueDocument(t, service.store, 1, "# First")
	editor := model.Actor{Kind: "user", ID: "alice"}
	const margin = 1024
	writer := crdt.New(crdt.WithClientID(7))
	fragment := writer.GetXmlFragment(fragmentName)
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		next, err := pmdoc.ParseForWrite(strings.Repeat(string(rune('a'+index%26))+"\n\n", 4096), tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	items := func() uint64 {
		t.Helper()
		count, ok := updateItems(crdt.EncodeStateAsUpdateV1(writer, nil))
		if !ok {
			t.Fatal("the history names more than one client")
		}
		return count
	}
	write(0)
	first := items()
	write(1)
	added := items() - first
	versions := 2 + int((maxUpdateItems-margin-first)/added) - 1
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	history, _ := updateItems(stored)
	room := maxUpdateItems - int(history)
	if room < margin || room > margin+int(added) {
		t.Fatalf("%d versions left %d items, %d each, want between %d and %d items left under the cap of %d", versions, history, added, margin, margin+int(added), maxUpdateItems)
	}
	writer, tree = nil, nil
	appendUpdates(t, NewPgVersioned(service.store), pictures, stored)
	appendUpdates(t, NewPgVersioned(service.store), linked, stored)
	seedServiceText(t, service, below, "Below the cap.\n")

	picturesOf := func(count int) string { return strings.Repeat("![](i)", count) }
	linkedOf := func(count int) string { return strings.Repeat("[![](i)](u)", count) }
	insert := func(artifactID, markdown string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, editor, nil)
		return err
	}
	near := room / 5
	t.Logf("%d versions left %d items, %d under the cap: the near edits insert %d pictures, the far one %d", versions, history, room, near, room/2)

	if err := insert(pictures, picturesOf(near)); err != nil {
		t.Errorf("an edit of %d pictures into a history %d items under the cap, within it in the base's form and past it in this build's: %v, want it taken as the base takes it", near, room, err)
	}
	if err := insert(linked, linkedOf(near)); err != nil {
		t.Errorf("an edit of %d linked images into a history %d items under the cap, within it in the base's form and past it in this build's: %v, want it taken as the base takes it", near, room, err)
	}
	if err := insert(below, picturesOf(near)); err != nil {
		t.Fatalf("an edit of %d pictures below the cap: %v", near, err)
	}
	if err := insert(below, linkedOf(near)); err != nil {
		t.Fatalf("an edit of %d linked images below the cap: %v", near, err)
	}

	for _, test := range []struct {
		what, artifactID string
		// holds is the markdown the edit leaves at the document's end, keys the attributes each
		// image element it wrote holds beside its source, alt text and title: none in the base's
		// form.
		holds string
		keys  []map[string]any
	}{
		{"pictures near the cap", pictures, picturesOf(near) + "\n", repeatedKeys(near, nil)},
		{"linked images near the cap", linked, picturesOf(near) + "\n", repeatedKeys(near, nil)},
		{"pictures and linked images below the cap", below, picturesOf(near) + "\n\n" + linkedOf(near) + "\n",
			append(repeatedKeys(near, map[string]any{"link": "", "linkTitle": ""}), repeatedKeys(near, map[string]any{"link": "u", "linkTitle": ""})...)},
	} {
		loaded := loadDocument(t, NewPgVersioned(service.store), test.artifactID)
		if markdown := docMarkdown(loaded.Doc); !strings.HasSuffix(markdown, "\n\n"+test.holds) {
			t.Errorf("%s: the stored document ends %.120q, want it to end in the %d bytes %.120q", test.what, markdown[max(0, len(markdown)-len(test.holds)):], len(test.holds), test.holds)
		}
		images := imageKeys(loaded.Doc)
		if len(images) != len(test.keys) {
			t.Errorf("%s: the stored document holds %d image elements, want %d", test.what, len(images), len(test.keys))
			continue
		}
		for index, keys := range images {
			if !equalKeys(keys, test.keys[index]) {
				t.Errorf("%s: image element %d holds %v beside its source, alt text and title, want %v", test.what, index, keys, test.keys[index])
				break
			}
		}
	}

	// Past the cap in the base's form too: rebuilt, as the base rebuilds it.
	head := historyHeadOf(t, service, pictures)
	if err := insert(pictures, picturesOf(room/2)); err != nil {
		t.Fatalf("an edit of %d pictures past the cap in either form: %v, want it rebuilt as the base rebuilds it", room/2, err)
	}
	if now := historyHeadOf(t, service, pictures); now.retired <= head.retired || now.first <= head.first {
		t.Fatalf("the stored history's head is %+v after an edit past the cap in either form, was %+v: want it rebuilt", now, head)
	}
}

func repeatedKeys(count int, keys map[string]any) []map[string]any {
	repeated := make([]map[string]any, count)
	for index := range repeated {
		repeated[index] = keys
	}
	return repeated
}

// imageKeys is, for each image element doc's fragment holds in document order, its attributes but
// the source, the alt text and the title every image element holds.
func imageKeys(doc *crdt.Doc) []map[string]any {
	var images []map[string]any
	var walk func(fragment *crdt.YXmlFragment)
	walk = func(fragment *crdt.YXmlFragment) {
		for _, child := range fragment.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			if element.NodeName == "image" {
				keys := map[string]any{}
				for name, value := range element.GetAttributeValues() {
					if name != "src" && name != "alt" && name != "title" {
						keys[name] = value
					}
				}
				images = append(images, keys)
			}
			walk(&element.YXmlFragment)
		}
	}
	walk(doc.GetXmlFragment(fragmentName))
	return images
}

func equalKeys(got, want map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for name, value := range want {
		if got[name] != value {
			return false
		}
	}
	return true
}
