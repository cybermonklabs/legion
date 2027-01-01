//go:build testhooks

package documents_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnUploadOverALinkedImageKeepsIDsAndCommentsAsOverALink(t *testing.T) {
	t.Parallel()
	const words, following = "Words beside it.", "After the image."
	for _, form := range []struct{ name, alone, aloneMoved, beside, besideMoved, besideBare string }{
		{
			name:  "a linked image",
			alone: "[![alt](https://example.com/a.png)](https://example.com/page)", aloneMoved: "[![alt](https://example.com/a.png)](https://example.com/other)",
			beside: "[![pic](https://example.com/b.png)](https://example.com/two) " + words, besideMoved: "[![pic](https://example.com/b.png)](https://example.com/three) " + words,
			besideBare: "![pic](https://example.com/b.png) " + words,
		},
		{
			name:  "a link",
			alone: "[alt](https://example.com/page)", aloneMoved: "[alt](https://example.com/other)",
			beside: "[pic](https://example.com/two) " + words, besideMoved: "[pic](https://example.com/three) " + words,
			besideBare: "pic " + words,
		},
	} {
		t.Run(form.name, func(t *testing.T) {
			document := func(alone, beside, tail string) string {
				return "Same.\n\nSame.\n\n" + alone + "\n\n" + beside + "\n\n" + following + "\n\nSame.\n\n" + tail + "\n"
			}
			rig := testserver.NewAnchorRig(t, testserver.TestServerOptions{}, document(form.alone, form.beside, "Tail."))
			ids := func() []string {
				var ids []string
				for _, block := range *rig.Blocks(t).Blocks {
					ids = append(ids, block.ID)
				}
				return ids
			}
			onWords, onFollowing := rig.Comment(t, "On the words.", words, nil), rig.Comment(t, "On the next paragraph.", following, nil)
			for _, upload := range []struct {
				name, markdown string
				changed        int
			}{
				{"text changed elsewhere", document(form.alone, form.beside, "Tail, changed."), 6},
				{"the address of the link beside the words changed", document(form.alone, form.besideMoved, "Tail, changed."), 3},
				{"the link beside the words taken away", document(form.alone, form.besideBare, "Tail, changed."), 3},
				{"the address of the link alone in its paragraph changed", document(form.aloneMoved, form.besideBare, "Tail, changed."), 2},
			} {
				before := ids()
				rig.Upload(t, upload.markdown)
				after := ids()
				if len(after) != len(before) {
					t.Fatalf("%s: %d blocks, want %d", upload.name, len(after), len(before))
				}
				for index := range before {
					if kept := after[index] == before[index]; kept != (index != upload.changed) {
						t.Errorf("%s: block %d keeps its id %t, want only block %d to take a fresh one", upload.name, index, kept, upload.changed)
					}
				}
				rig.RequireComment(t, upload.name, onWords.ID, apitest.Placement{Quote: words, Block: &after[3], AnchorBlock: after[3]})
				rig.RequireComment(t, upload.name, onFollowing.ID, apitest.Placement{Quote: following, Block: &after[4], AnchorBlock: after[4]})
			}
		})
		t.Run(form.name+" on two equal paragraphs, one deleted", func(t *testing.T) {
			rig := testserver.NewAnchorRig(t, testserver.TestServerOptions{}, "Head.\n\n"+form.beside+"\n\n"+form.beside+"\n\nTail.\n")
			before := *rig.Blocks(t).Blocks
			comment := rig.Comment(t, "On the first.", words, new(0))
			rig.Upload(t, "Head.\n\n"+form.beside+"\n\nTail.\n")
			after := *rig.Blocks(t).Blocks
			if len(after) != 3 || after[0].ID != before[0].ID || after[1].ID != before[1].ID || after[2].ID != before[3].ID {
				t.Errorf("the blocks after the deletion are %+v, want the ids of blocks 0, 1 and 3 of %+v", after, before)
			}
			rig.RequireComment(t, "after one of two equal paragraphs was deleted", comment.ID, apitest.Placement{Quote: words, Orphaned: true})
		})
	}
}
