package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func asAgentReadsIt(t *testing.T, service *Service, document string) string {
	t.Helper()
	text, err := service.TextWithAsks(context.Background(), document, false)
	if err != nil {
		t.Fatalf("read %s as an agent reads it: %v", document, err)
	}
	requireNoAskServerAttributes(t, document, text.Markdown)
	return text.Markdown + "\nasks:\n" + askLines(text.Asks)
}

func askLines(entries []model.TextAsk) string {
	var lines strings.Builder
	for _, entry := range entries {
		lines.WriteString("#" + entry.BlockID)
		if entry.State != "" {
			lines.WriteString(` state="` + entry.State + `"`)
		}
		if entry.AnsweredBy != "" {
			lines.WriteString(` answered_by="` + entry.AnsweredBy + `"`)
		}
		if entry.AnsweredAt != "" {
			lines.WriteString(` answered_at="` + entry.AnsweredAt + `"`)
		}
		if entry.Selected != nil {
			selected, _ := json.Marshal(*entry.Selected)
			lines.WriteString(" selected=" + string(selected))
		}
		if entry.Answer != nil {
			lines.WriteString(` answer="` + *entry.Answer + `"`)
		}
		if entry.CopiedFrom != "" {
			lines.WriteString(` copied_from="` + entry.CopiedFrom + `"`)
		}
		if entry.CopiedFromDocument != "" {
			lines.WriteString(` copied_from_document="` + entry.CopiedFromDocument + `"`)
		}
		lines.WriteString("\n")
	}
	return lines.String()
}

func requireNoAskServerAttributes(t *testing.T, document, markdown string) {
	t.Helper()
	for _, line := range strings.Split(markdown, "\n") {
		kind, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(line, " \t>"))
		if !opens || kind != "ask" {
			continue
		}
		for _, name := range expectedAskServerAttributes {
			if _, held := attrs[name]; held {
				t.Fatalf("the text of %s an agent reads carries the server-owned ask attribute %s:\n%s", document, name, markdown)
			}
		}
	}
}

func seedAnsweredAskBlock(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	writeEarlierReleasesAskAttributes(t, service, artifactID)
	return ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\" selected=\"[]\"}\nShip it?\n:::\n\nContext.\n"
}

// The live document can hold every server-owned attribute of an ask block, as an earlier release
// wrote them, and the text routes take them off all the same (TextWithAsks): read through the
// room that holds the document and through the cache once no room does, with its blocks and
// without, the markdown an agent reads holds none of them, the blocks' byte ranges index that
// markdown, the token is the document's own, and the answer reads in the asks member.
// If this test fails because it is brittle, delete it.
func TestTheTextAnAgentReadsHoldsNoServerOwnedAskAttributeTheLiveDocumentHolds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	repaired := seedAnsweredAskBlock(t, service, artifactID)
	live, token, err := service.TextWithToken(ctx, artifactID)
	if err != nil || live != repaired {
		t.Fatalf("the live document reads %q (%v), want an earlier release's attributes on its ask block:\n%s", live, err, repaired)
	}
	answeredAt := strings.Split(strings.Split(repaired, `answered_at="`)[1], `"`)[0]
	const served = ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nContext.\n"
	wantAsks := `#ask-block state="answered" answered_by="alice" answered_at="` + answeredAt + `" selected=[]` + "\n"
	block := served[:strings.Index(served, "\n\nContext.")]
	read := func(what string) {
		t.Helper()
		for _, withBlocks := range []bool{false, true} {
			text, err := service.TextWithAsks(ctx, artifactID, withBlocks)
			if err != nil {
				t.Fatalf("%s, blocks %t: %v", what, withBlocks, err)
			}
			if text.Markdown != served || text.Token != token {
				t.Fatalf("%s, blocks %t: the text reads %q with token %q, want %q with the document's own token %q", what, withBlocks, text.Markdown, text.Token, served, token)
			}
			if got := askLines(text.Asks); got != wantAsks {
				t.Fatalf("%s, blocks %t: the asks read %q, want %q", what, withBlocks, got, wantAsks)
			}
			if withBlocks != (len(text.Blocks) > 0) {
				t.Fatalf("%s, blocks %t: %d blocks", what, withBlocks, len(text.Blocks))
			}
			for _, listed := range text.Blocks {
				if listed.ID == "ask-block" && text.Markdown[listed.From:listed.To] != block {
					t.Fatalf("%s: the ask block's range [%d, %d) reads %q in the text served, want the block as it serves it, %q", what, listed.From, listed.To, text.Markdown[listed.From:listed.To], block)
				}
			}
		}
	}
	read("the room's read")
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
	read("the cold read")
	read("the cached read")
}
