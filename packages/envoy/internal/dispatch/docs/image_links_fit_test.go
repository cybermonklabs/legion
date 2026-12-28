package docs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAWriteTooLargeWithItsImageLinksIsStoredWithoutThem(t *testing.T) {
	t.Parallel()
	const address = "https://u.com/"
	linked := strings.Repeat("[![](i)]("+address+strings.Repeat("a", 9_900)+")\n\n", 104)
	unlinked := strings.Repeat("![](i)\n\n", 104)
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000))
	alice := model.Actor{Kind: "user", ID: "alice"}
	stored := func(t *testing.T, service *Service, artifactID string) (string, string) {
		t.Helper()
		markdown, token, err := service.TextWithToken(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
		if room := docMarkdown(loaded.Doc); room != markdown {
			t.Errorf("the live document renders %d bytes opening %.60q, and its text reads %d opening %.60q", len(room), room, len(markdown), markdown)
		}
		return markdown, token
	}
	for _, write := range []struct {
		name, before, want string
		write              func(t *testing.T, service *Service, artifactID string) (token string)
	}{
		{"an edit", linked + "Before.\n", unlinked + "Before.\n\n" + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: prose}}, alice, nil)
			if err != nil {
				t.Fatalf("the edit = %v, want it taken", err)
			}
			if strings.Contains(outcome.Written, address) || !strings.Contains(outcome.Written, "word word") {
				t.Errorf("the edit's answer reads back %.200q, want the stored text, which holds no link", outcome.Written)
			}
			return outcome.Token
		}},
		{"an accepted suggestion", linked + "Before.\n", unlinked + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice}, "Before.", nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", prose, alice); err != nil {
				t.Fatalf("the accepted suggestion = %v, want it taken", err)
			}
			return ""
		}},
		{"a replacement", "Before.\n", unlinked + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			answered, err := joinedReplaceText(service, artifactID, linked+prose+"\n", alice)
			if err != nil {
				t.Fatalf("the replacement = %v, want it taken", err)
			}
			if answered != unlinked+prose+"\n" {
				t.Errorf("the replacement answers %d bytes opening %.60q, want the stored text", len(answered), answered)
			}
			return ""
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			var logged bytes.Buffer
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service := newTestServiceOnTo(t, database, slog.New(slog.NewJSONHandler(&logged, nil)))
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, write.before)
			if markdown, _ := stored(t, service, artifactID); markdown != write.before {
				t.Fatalf("the document before the write reads %d bytes, want its %d with every link", len(markdown), len(write.before))
			}
			token := write.write(t, service, artifactID)
			markdown, stands := stored(t, service, artifactID)
			if markdown != write.want {
				t.Errorf("after the write the document reads %d bytes opening %.60q, want %d opening %.60q", len(markdown), markdown, len(write.want), write.want)
			}
			if token != "" && token != stands {
				t.Errorf("the write answers token %s, and the document's is %s", token, stands)
			}
			if lines := logged.String(); !strings.Contains(lines, `"room":"`+artifactID+`","links":104`) || strings.Contains(lines, address) {
				t.Errorf("the log holds %.600q, want the document and its 104 links with no address", lines)
			}
		})
	}
}

func TestAWriteTooLargeWithAndWithoutItsImageLinksIsRefusedAsWithoutThem(t *testing.T) {
	t.Parallel()
	prose := strings.TrimSpace(strings.Repeat("word ", 220_000))
	_, linked := SeedRendering("[![](i)](https://u.com \"t\")\n\n" + prose + "\n")
	_, unlinked := SeedRendering("![](i)\n\n" + prose + "\n")
	if !errors.Is(linked, ErrDocumentTooLarge) || unlinked == nil || linked.Error() != unlinked.Error() {
		t.Fatalf("a document too large either way is refused with its link as %q, want %q", linked, unlinked)
	}
	heavy := strings.Repeat("# a\n", 16_384)
	_, linked = SeedRendering("[![](i)](https://u.com)\n\n" + heavy)
	_, unlinked = SeedRendering("![](i)\n\n" + heavy)
	if !errors.Is(linked, ErrDocumentTooLarge) && !errors.Is(linked, pmdoc.ErrTooManyElements) || unlinked == nil {
		t.Fatalf("a document too heavy either way is refused with its link as %v and without as %v", linked, unlinked)
	}
}
