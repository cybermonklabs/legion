package mergebot

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestTreeCheckPostDoesNotExposeDispatchIntent(t *testing.T) {
	t.Parallel()
	id := uuid.Must(uuid.NewV7())
	for _, kind := range []TreeCheckKind{TreeKindHead, TreeKindMergeGroup} {
		t.Run(string(kind), func(t *testing.T) {
			c := TreeCheck{Repo: "acme/widgets", ID: id, Kind: kind, HeadSHA: "1111111111111111111111111111111111111111"}
			first := treeCheckPost(c).ExternalID
			if first == "" || strings.Contains(first, id.String()) {
				t.Fatalf("check external identity exposes dispatch intent: %q", first)
			}
			if again := treeCheckPost(c).ExternalID; again != first {
				t.Fatalf("check external identity changed across reads: %q != %q", again, first)
			}
			c.ID[15] ^= 1
			if other := treeCheckPost(c).ExternalID; other == first {
				t.Fatalf("distinct intents share one check identity: %q", other)
			}
		})
	}
}
