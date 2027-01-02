package refs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestASaveKeepsItsBlockTextsThroughTheStoreView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	save := func(version int, parts ...part) {
		t.Helper()
		markdown, blocks := documentOf(parts)
		if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, version, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
			t.Fatalf("save version %d: %v", version, err)
		}
	}
	keeps := part{"b1", "paragraph", "This paragraph stays."}
	save(1, keeps, part{"b2", "paragraph", "The first text."})
	save(2, keeps, part{"b2", "paragraph", "The second text."})
	save(3, keeps)
	save(4, keeps, part{"b2", "paragraph", "The second text."})
	for version, want := range map[int]string{1: "The first text.", 2: "The second text.", 3: "removed", 4: "The second text."} {
		at, err := BlockTextAt(ctx, tx, artifact, "b2", version)
		if err != nil {
			t.Fatalf("read block b2 at version %d: %v", version, err)
		}
		got := "removed"
		if at.Text != nil {
			got = *at.Text
		}
		if got != want {
			t.Errorf("block b2 at version %d is %q, want %q", version, got, want)
		}
	}
}
