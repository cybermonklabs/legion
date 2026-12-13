package mentions

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// mustHeadRefs is HeadRefs, failing t where the engine reads or writes nothing.
func mustHeadRefs(t testing.TB, value string, limit int, ellipsis string, origins text.Origins) string {
	t.Helper()
	head, err := HeadRefs(value, limit, ellipsis, origins)
	if err != nil {
		t.Fatalf("HeadRefs(%.80q, %d): %v", value, limit, err)
	}
	return head
}

// mustHeadRefsOfPiece is HeadRefsOfPiece, failing t where the engine reads or writes nothing.
func mustHeadRefsOfPiece(t testing.TB, piece string, limit int, ellipsis string, origins text.Origins) string {
	t.Helper()
	head, err := HeadRefsOfPiece(piece, limit, ellipsis, origins)
	if err != nil {
		t.Fatalf("HeadRefsOfPiece(%.80q, %d): %v", piece, limit, err)
	}
	return head
}

// mustExtract is text.Extract, failing t where the engine reads no syntax tree.
func mustExtract(t testing.TB, body string, origins text.Origins) []text.Ref {
	t.Helper()
	refs, err := text.Extract(body, origins)
	if err != nil {
		t.Fatalf("Extract(%.80q): %v", body, err)
	}
	return refs
}

// mustExtractAt is text.ExtractAt, failing t where the engine reads no syntax tree.
func mustExtractAt(t testing.TB, body string, origins text.Origins) []text.Located {
	t.Helper()
	located, err := text.ExtractAt(body, origins)
	if err != nil {
		t.Fatalf("ExtractAt(%.80q): %v", body, err)
	}
	return located
}
