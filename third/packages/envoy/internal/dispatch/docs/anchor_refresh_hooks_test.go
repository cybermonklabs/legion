//go:build testhooks

package docs

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAWriteBesideAnchoredCommentsPassesOverTheDocumentOnceMore(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	passes := func(document, find, with string) []string {
		t.Helper()
		service.startBlockWork()
		if _, err := joinedApplyOps(service, document, []model.EditOp{{Op: "replace", Find: find, With: with}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("change %q: %v", find, err)
		}
		var work blockWorkJSON
		if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
			t.Fatalf("read the work of the write: %v", err)
		}
		if len(work.Whole) > 0 {
			t.Fatalf("the write read or rendered its document whole: %+v", work.Whole)
		}
		sites := make([]string, 0, len(work.Streamed))
		for _, pass := range work.Streamed {
			sites = append(sites, pass.Site)
		}
		slices.Sort(sites)
		return sites
	}
	plain := createDocument(t, service.store, "# First")
	seedServiceText(t, service, plain, "Paragraph 0.\n\nParagraph 1.\n\nLast words 0.\n")
	settleCurrentGeneration(t, service, plain)
	comments := commentEverySecondParagraph(t, service, artifactID, 40)
	beside, anchored := passes(plain, "Last words 0.", "Last words 1."), passes(artifactID, "Last words 0.", "Last words 1.")
	want := append([]string{"anchors"}, beside...)
	slices.Sort(want)
	if !slices.Equal(anchored, want) {
		t.Errorf("the write beside %d anchored comments passes over its document for %q, want what the write beside none does and once for the anchors, %q", comments, anchored, want)
	}
}
