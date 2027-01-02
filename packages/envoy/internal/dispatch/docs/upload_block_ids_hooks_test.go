//go:build testhooks

package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnUploadOverAnAnsweredAskKeepsTheCommentOnItsOption(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Opening paragraph.\n\n"+
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose?\n\n"+
		"- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n\nClosing paragraph.\n")
	settleCurrentGeneration(t, service, artifactID)
	answerAskOfBlock(t, service, artifactID, "ask-1", model.AskAnswer{
		User: "alice", Selected: []string{"REST"}, Text: new("Ship REST first."),
		At: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	})
	settleCurrentGeneration(t, service, artifactID)
	writeEarlierReleasesAskAttributes(t, service, artifactID)
	markdown := roomMarkdown(t, service, artifactID)
	if !strings.Contains(markdown, `state="answered"`) {
		t.Fatalf("the document's text holds no answered ask, so the row proves nothing:\n%s", markdown)
	}
	thread := uploadThread{id: uploadThreadID(0), quote: "Matches the existing", paragraph: "REST: Matches the existing platform"}
	anchorUploadThread(t, service, artifactID, thread)

	if _, err := joinedReplaceText(service, artifactID, roomMarkdown(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload of the document's own text = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	requireThreadOnItsParagraph(t, service, liveTree(t, service, artifactID), thread)
}
