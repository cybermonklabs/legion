//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"
)

// A stored version with a matching renderer stamp serves its bytes without rendering its tree. A
// rendering stamped 4 can hold a paragraph of x, a hard break and inline HTML <div> with the HTML
// at its line's start, where this build writes it four columns in (pmdoc.RendererVersion). The test
// seeds such a row, and the reads with and without blocks must answer one text for one document
// token.
func TestATextReadOfAVersionAnEarlierRendererWroteUnderTheSameStampAnswersOneText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedSettledDocument(t, service, artifactID, "x\\\n    <div>\n")
	const earlierRendering = "x\\\n<div>\n"
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, renderer_version = 4 where artifact_id = $1
	`, artifactID, earlierRendering); err != nil {
		t.Fatalf("store the earlier renderer's bytes under renderer version 4: %v", err)
	}

	text, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	withBlocks, blocksToken, _, err := service.TextWithTokenAndBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's text with its blocks: %v", err)
	}
	if token != blocksToken {
		t.Fatalf("the two reads answered the document tokens %s and %s", token, blocksToken)
	}
	if text != withBlocks {
		t.Fatalf("document token %s answers %q without blocks and %q with them", token, text, withBlocks)
	}
}
