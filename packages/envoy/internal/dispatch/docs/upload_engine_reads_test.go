package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARepeatedUploadOfItsOwnRenderingReadsTheEngineThreeTimes: an upload whose markdown is the
// rendering it stores, committed, reads that markdown once for its parse, its read-back and the
// measure of its growth, once for the syntax its references are found by, and once on the version
// tree store for the display tree its version stores, as c-engine-limits' repeated upload does. It
// runs alone, since the engine's count is the process's.
func TestARepeatedUploadOfItsOwnRenderingReadsTheEngineThreeTimes(t *testing.T) {
	// Not parallel: it counts the shared engine's reads (mdengine.Shared().Reads), which every test beside it adds to.
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "# Uploads\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	upload := func(markdown string) WrittenText {
		t.Helper()
		precondition := liveDocumentToken(t, service, artifactID)
		var written WrittenText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			written, err = WriteDocumentText(ctx, service, artifactID, markdown, alice, nil, false, precondition)
			return err
		}); err != nil {
			t.Fatalf("upload %d bytes: %v", len(markdown), err)
		}
		return written
	}
	var text strings.Builder
	text.WriteString("# Uploads\n\nRevision token r0, written beside dispatch://DOC-1.\n")
	for section := 1; section <= 20; section++ {
		fmt.Fprintf(&text, "\n## Section %d\n\nThe outbox publishes each committed event to its issue topic, and every session that watches the issue receives it.\n", section)
	}
	first := upload(text.String())
	if err := service.VersionTreesStoredForTest(context.Background()); err != nil {
		t.Fatalf("wait for the first upload's version tree: %v", err)
	}
	again := strings.Replace(first.Markdown, "token r0", "token r1", 1)
	engine, err := mdengine.Shared()
	if err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	before := engine.Reads()
	second := upload(again)
	if err := service.VersionTreesStoredForTest(context.Background()); err != nil {
		t.Fatalf("wait for the second upload's version tree: %v", err)
	}
	reads := engine.Reads() - before
	if second.Markdown != again {
		t.Fatalf("the second upload stored %d bytes other than the %d it sent, so it was not its own rendering", len(second.Markdown), len(again))
	}
	if reads > 3 {
		t.Errorf("the repeated upload made %d engine reads, want at most 3", reads)
	}
}
