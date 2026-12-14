package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A version's block index reads each version it compares whole once, and takes the read a write
// made of the version's own text: an upload's read-back, or the read an agent edit's judgement made
// of the text its settlement stores (versionReads). So the settlement after an agent edit, and an
// upload, parse the version before it alone. With the edit's read dropped before its settlement,
// the settlement parses both versions it compares.
func TestAWriteParsesOnlyTheVersionBeforeTheOneItWrites(t *testing.T) {
	t.Parallel()
	// The check keeps its id through an upload, so its block is compared in place.
	const seed = "First paragraph.\n\n:::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result.\n:::\n\nThird paragraph.\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	edit := func(t *testing.T, service *Service, id, words string) {
		t.Helper()
		find := liveLine(t, service, id, "The server records")
		if _, err := joinedApplyOps(service, id, []model.EditOp{{Op: "replace", Find: find, With: words}}, alice, nil); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(t *testing.T, service *Service, id, words string) {
		t.Helper()
		markdown := strings.Replace(seed, "The server records a result.", words, 1)
		token := liveDocumentToken(t, service, id)
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := WriteDocumentText(ctx, service, id, markdown, alice, nil, false, token)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []struct {
		name string
		// write changes the check's words to words; settle, where non-nil, stores the version.
		write  func(t *testing.T, service *Service, id, words string)
		settle func(t *testing.T, service *Service, id string)
		// drop drops the edit's read before its settlement.
		drop   bool
		parses int
	}{
		{name: "an agent edit and its settlement", write: edit, settle: settleBrowserWrite, parses: 1},
		{name: "an agent edit and its settlement with the edit's read dropped", write: edit, settle: settleBrowserWrite, drop: true, parses: 2},
		{name: "an upload", write: upload, parses: 1},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			service, id := newTestService(t)
			seedServiceText(t, service, id, seed)
			path.write(t, service, id, "The server records a result, once.")
			if path.settle != nil {
				path.settle(t, service, id)
			}
			service.readings.take()
			path.write(t, service, id, "The server records a result, twice.")
			if path.settle != nil {
				if path.drop {
					service.versionReads.take(id)
				}
				path.settle(t, service, id)
			}
			if readings := service.readings.take(); readings.Different == 0 || readings.Parses != path.parses {
				t.Fatalf("the second write's block index answered %+v: want a block compared in place and %d versions parsed", readings, path.parses)
			}
		})
	}
}

// liveLine is the live document's line that starts with prefix.
func liveLine(t *testing.T, service *Service, id, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(liveMarkdownOf(t, service, id), "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("the live document holds no line starting %q", prefix)
	return ""
}
