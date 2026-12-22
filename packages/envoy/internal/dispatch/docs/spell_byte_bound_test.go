package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
)

// boundFiller is n bytes of paragraphs every build writes as they are, each ending in a blank line.
func boundFiller(n int) string {
	line := strings.Repeat("filler ", 13) + "end"
	paragraphs := n / (len(line) + 2)
	return strings.Repeat(line+"\n\n", paragraphs-1) + line + strings.Repeat("x", n%(len(line)+2)) + "\n\n"
}

// titledLink is a paragraph linking x to https://u.test under title, as markdown writes it.
func titledLink(title string) string { return "see [x](https://u.test \"" + title + "\")\n" }

// The forms of a link title of 200 blank lines: as the tree holds it, which the base's bytes write
// raw; spelled faithfully, much longer; and within the byte bound, each line break a space.
var (
	breaksTitle        = strings.Repeat("a\n\n", 200) + "b"
	spelledBreaksTitle = strings.Repeat("a\n&#10;", 200) + "b"
	spacedBreaksTitle  = strings.Repeat("a  ", 200) + "b"
)

// An upload whose spelling passes the byte bound, where the base's bytes of it fit, spells nothing
// under its lock and is stored within the bound, never refused. Its bytes stay within the bound by
// a reference every build writes inline, and its link title of many line breaks is spelled past
// the bound faithfully and within it with the breaks as spaces.
func TestAnUploadPastTheByteBoundIsStoredWithinItSpellingNothingUnderItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", nil)
	target := "https://u.test/" + strings.Repeat("a", 45)
	sent, written := "[r]: "+target+"\n\n"+strings.Repeat("[x][r]\n\n", 40), strings.Repeat("[x]("+target+")\n\n", 40)
	filler := boundFiller(pmdoc.MaxDocumentBytes - 2 - len(written) - len(titledLink(breaksTitle)))
	upload := sent + filler + titledLink(spelledBreaksTitle)
	if len(upload) > pmdoc.MaxDocumentBytes || len(written+filler+titledLink(spelledBreaksTitle)) <= pmdoc.MaxDocumentBytes {
		t.Fatalf("the upload is %d bytes, want it within the bound and its faithful spelling past it", len(upload))
	}

	answer := uploadRequest(t, service, artifactID, upload)

	if counts := spellingEventCounts(t, registry); counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want no spelling under the lock", counts)
	}
	if want := written + filler + titledLink(spacedBreaksTitle); answer != want {
		t.Fatalf("the upload answers %d bytes, want %d, the title's line breaks spaces within the bound", len(answer), len(want))
	}
	settleBrowserWrite(t, service, artifactID)
	if stored := latestVersionMarkdown(t, service, artifactID); stored != answer {
		t.Fatalf("the version stores %d bytes, want the %d the upload answered", len(stored), len(answer))
	}
}

// An API edit that adds only line feeds to a link title, landed while the room still holds a
// browser's tree its settlement has not versioned, so that this build's rendering passes the byte
// bound while the base's bytes stay within it, spells again within the bound before its lock, as
// one of its tries: it counts one retry and no spelling under the lock, and is stored within the
// bound with the title's line breaks as spaces, beside the browser's text.
func TestAnEditPastTheByteBoundSpellsWithinItBeforeItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	const typed = "Typed.\n\n"
	filler := boundFiller(pmdoc.MaxDocumentBytes - 2 - len(typed) - len(titledLink(breaksTitle)))
	seedRoom(t, service, artifactID, filler+titledLink("a"), nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	editLiveTree(t, service, artifactID, appendParagraph("Typed."))
	waitForLandedAppends(t, service, artifactID)
	if len(filler+titledLink(spelledBreaksTitle)+typed) <= pmdoc.MaxDocumentBytes {
		t.Fatal("the title's faithful spelling keeps the document within the bound: this test proves nothing")
	}
	edit := []model.EditOp{{Op: "replace", Find: `[x](https://u.test "a")`, With: `[x](https://u.test "` + spelledBreaksTitle + `")`}}

	editRequest(t, service, artifactID, edit, nil)

	if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 1 || counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want one retry and no spelling under the lock", counts)
	}
	stored := latestVersionMarkdown(t, service, artifactID)
	if len(stored) > pmdoc.MaxDocumentBytes || !strings.Contains(stored, titledLink(spacedBreaksTitle)) || !strings.Contains(stored, "Typed.") {
		t.Fatalf("the version stores %d bytes, want the title's line breaks spaces within the bound and the browser's text", len(stored))
	}
}
