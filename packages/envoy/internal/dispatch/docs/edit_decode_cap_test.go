package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var editNearTheDecodeCapGroups = rowGroups{
	"TestAnEditNearTheDecodeCapIsTakenWhereTheBaseTakesIt":               {"pictures near the cap"},
	"TestAnEditOfLinkedImagesNearTheDecodeCapIsTakenWhereTheBaseTakesIt": {"linked images near the cap"},
	"TestAnEditBelowTheDecodeCapKeepsThisBuildsForm":                     {"pictures and linked images below the cap"},
}

//nolint:paralleltest // it holds a history of a million items (TestAnUploadPastTheDecodeCapRebuildsTheDocument measured what one costs).
func TestAnEditNearTheDecodeCapIsTakenWhereTheBaseTakesIt(t *testing.T) {
	editNearTheDecodeCapRows(t)
}

//nolint:paralleltest // it holds a history of a million items (TestAnUploadPastTheDecodeCapRebuildsTheDocument measured what one costs).
func TestAnEditOfLinkedImagesNearTheDecodeCapIsTakenWhereTheBaseTakesIt(t *testing.T) {
	editNearTheDecodeCapRows(t)
}

func TestAnEditBelowTheDecodeCapKeepsThisBuildsForm(t *testing.T) {
	t.Parallel()
	editNearTheDecodeCapRows(t)
}

func editNearTheDecodeCapRows(t *testing.T) {
	rows := editNearTheDecodeCapGroups.runner(t)
	service, pictures := newTestService(t)
	service.settle = time.Hour
	editor := model.Actor{Kind: "user", ID: "alice"}
	const room = 8192
	const near = room / 5
	storeNearTheCap := func(t *testing.T, artifactID string) {
		t.Helper()
		appendUpdates(t, NewPgVersioned(service.store), artifactID, historyOf(t, parsed(t, "Stored.\n"), maxUpdateItems-room))
	}

	picturesOf := func(count int) string { return strings.Repeat("![](i)", count) }
	linkedOf := func(count int) string { return strings.Repeat("[![](i)](u)", count) }
	insert := func(artifactID, markdown string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, editor, nil)
		return err
	}
	requireStored := func(t *testing.T, what, artifactID, holds string, keys []map[string]any) {
		t.Helper()
		loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
		if markdown := docMarkdown(loaded.Doc); !strings.HasSuffix(markdown, "\n\n"+holds) {
			t.Errorf("%s: the stored document ends %.120q, want it to end in the %d bytes %.120q", what, markdown[max(0, len(markdown)-len(holds)):], len(holds), holds)
		}
		images := imageKeys(loaded.Doc)
		if len(images) != len(keys) {
			t.Errorf("%s: the stored document holds %d image elements, want %d", what, len(images), len(keys))
			return
		}
		for index, got := range images {
			if !equalKeys(got, keys[index]) {
				t.Errorf("%s: image element %d holds %v beside its source, alt text and title, want %v", what, index, got, keys[index])
				break
			}
		}
	}

	rows.run(t, "pictures near the cap", func(t *testing.T) {
		storeNearTheCap(t, pictures)
		if err := insert(pictures, picturesOf(near)); err != nil {
			t.Errorf("an edit of %d pictures into a history %d items under the cap, within it in the base's form and past it in this build's: %v, want it taken as the base takes it", near, room, err)
		}
		requireStored(t, "pictures near the cap", pictures, picturesOf(near)+"\n", repeatedKeys(near, nil))
		head := historyHeadOf(t, service, pictures)
		if err := insert(pictures, picturesOf(room/2)); err != nil {
			t.Fatalf("an edit of %d pictures past the cap in either form: %v, want it rebuilt as the base rebuilds it", room/2, err)
		}
		if now := historyHeadOf(t, service, pictures); now.retired <= head.retired || now.first <= head.first {
			t.Fatalf("the stored history's head is %+v after an edit past the cap in either form, was %+v: want it rebuilt", now, head)
		}
	})

	rows.run(t, "linked images near the cap", func(t *testing.T) {
		linked := createIssueDocument(t, service.store, 1, "# First")
		storeNearTheCap(t, linked)
		if err := insert(linked, linkedOf(near)); err != nil {
			t.Errorf("an edit of %d linked images into a history %d items under the cap, within it in the base's form and past it in this build's: %v, want it taken as the base takes it", near, room, err)
		}
		requireStored(t, "linked images near the cap", linked, picturesOf(near)+"\n", repeatedKeys(near, nil))
	})

	rows.run(t, "pictures and linked images below the cap", func(t *testing.T) {
		below := createIssueDocument(t, service.store, 1, "# First")
		seedServiceText(t, service, below, "Below the cap.\n")
		if err := insert(below, picturesOf(near)); err != nil {
			t.Fatalf("an edit of %d pictures below the cap: %v", near, err)
		}
		if err := insert(below, linkedOf(near)); err != nil {
			t.Fatalf("an edit of %d linked images below the cap: %v", near, err)
		}
		requireStored(t, "pictures and linked images below the cap", below, picturesOf(near)+"\n\n"+linkedOf(near)+"\n",
			append(repeatedKeys(near, map[string]any{"link": "", "linkTitle": ""}), repeatedKeys(near, map[string]any{"link": "u", "linkTitle": ""})...))
	})
}

func repeatedKeys(count int, keys map[string]any) []map[string]any {
	repeated := make([]map[string]any, count)
	for index := range repeated {
		repeated[index] = keys
	}
	return repeated
}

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
