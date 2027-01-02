//go:build testhooks

package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnUploadLeavesACommentOnOneOfTwoEqualTextsWhereItIs(t *testing.T) {
	t.Parallel()
	const equal, changed = "the same words", "the same new words"
	texts := map[string]string{
		"cells of one row":      "| a | b |\n| --- | --- |\n| the same words | the same words |\n| x | y |\n",
		"cells of two rows":     "| a | b |\n| --- | --- |\n| the same words | y |\n| the same words | y |\n",
		"items of a list":       "- the same words\n- the same words\n- another item\n",
		"items of two lists":    "- the same words\n\n1. the same words\n",
		"paragraphs of an item": "- the same words\n\n  the same words\n\n- another item\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newUploadRig(t)
			for _, codec := range []doctext.Codec{doctext.Go(), editorsCode()} {
				for commented, other := range []int{1, 0} {
					artifactID := rig.stored(t, "Above.\n\n"+text+"\nBelow.\n", true)
					markOccurrence(t, rig.service, artifactID, uploadCommentID(1000*rig.documents+500), equal, new(commented))
					want := liveTree(t, rig.service, artifactID)
					settleCurrentGeneration(t, rig.service, artifactID)
					at := 0
					pmdoc.Walk(want, func(node *pmdoc.Node) bool {
						if node.Text == equal {
							if at == other {
								node.Text = changed
							}
							at++
						}
						return true
					})
					if at != 2 {
						t.Fatalf("the document holds %d texts %q, want 2", at, equal)
					}
					before, after, _ := strings.Cut(text, equal)
					uploaded := before + changed + after
					if other == 1 {
						uploaded = before + equal + strings.Replace(after, equal, changed, 1)
					}
					rig.service.codec = codec
					rig.replace(t, t.Context(), artifactID, "Above.\n\n"+uploaded+"\nBelow.\n")
					if got := liveTree(t, rig.service, artifactID); !got.EqualWithBlockIDs(want) {
						var is, wants strings.Builder
						writeTree(&is, got, "")
						writeTree(&wants, want, "")
						t.Errorf("%T, a comment on text %d: the upload leaves\n%s\nwant\n%s", codec, commented, is.String(), wants.String())
					}
				}
			}
		})
	}
}
