package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARepeatedUploadOfItsOwnRenderingReadsTheEngineTwice: an upload whose markdown is the
// rendering it stores reads that markdown once for its parse, read-back, growth measure and
// references, and once on the version tree store for its display tree. It runs alone, since the
// engine's count is the process's.
func TestARepeatedUploadOfItsOwnRenderingReadsTheEngineTwice(t *testing.T) {
	// Not parallel: it measures the process-wide engine's read count.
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
	if reads > 2 {
		t.Errorf("the repeated upload made %d engine reads, want at most 2", reads)
	}
}

func TestAnEditVersionsItsAlreadyReadRenderingReadingOnlyTheEarlierBlockText(t *testing.T) {
	// Not parallel: the engine's read count belongs to the process.
	service, artifactID := newTestService(t)
	const initial = "# Edits\n\nRevision token r0 beside dispatch://DOC-1.\n"
	const wanted = "# Edits\n\nRevision token r1 beside dispatch://DOC-1.\n"
	seedServiceText(t, service, artifactID, initial)
	if err := service.VersionTreesStoredForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	engine, err := mdengine.Shared()
	if err != nil {
		t.Fatal(err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "token r0", With: "token r1"}}, alice, nil)
		if err != nil {
			return err
		}
		if !outcome.Changed || outcome.Applied != 1 || outcome.Written != "Revision token r1 beside dispatch://DOC-1." {
			t.Errorf("edit outcome = %+v", outcome)
		}
		if read := ledgerFrom(ctx).ReadBackOf(artifactID, wanted); read == nil {
			t.Error("the edit discarded the strict read of the rendering it stores")
		}
		// The earlier version was indexed by an earlier request, so this request has no
		// strict-with-syntax reading of its block text.
		before := engine.Reads()
		version, err := service.SnapshotVersion(ctx, artifactID, alice)
		reads := engine.Reads() - before
		if reads != 1 {
			t.Errorf("versioning the edit made %d more engine reads, want 1 for the earlier block text", reads)
		}
		if err == nil && !version.Wrote {
			t.Error("the changed document wrote no version")
		}
		t.Logf("version engine reads=%d", reads)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := latestVersionMarkdown(t, service, artifactID); got != wanted {
		t.Fatalf("stored markdown=%q, want %q", got, wanted)
	}
}
