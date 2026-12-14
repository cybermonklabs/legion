package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A version's block index reads each version it compares whole once, and takes the reads the
// document's earlier writes made in this process (versionReads): an edit's judgement reads the
// text its settlement stores, a plan reads the version it indexes, and an upload's read-back is the
// version it writes. So the settlement after an agent edit, and an upload after an upload, parse
// no version. With no read held, the settlement parses both versions it compares, and the upload,
// whose own read-back it holds, the version before it.
func TestAWriteParsesNoVersionAnEarlierWriteOfTheDocumentRead(t *testing.T) {
	t.Parallel()
	// The check keeps its id through an upload, so its block is compared in place.
	const seed = "First paragraph.\n\n:::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result.\n:::\n\nThird paragraph.\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, path := range []struct {
		name        string
		unheldParse int
		// write changes the check's words to words; settle, where non-nil, stores the version.
		write  func(t *testing.T, service *Service, id, words string)
		settle func(t *testing.T, service *Service, id string)
	}{
		{
			name:        "an agent edit and its settlement",
			unheldParse: 2,
			write: func(t *testing.T, service *Service, id, words string) {
				t.Helper()
				find := liveLine(t, service, id, "The server records")
				if _, err := joinedApplyOps(service, id, []model.EditOp{{Op: "replace", Find: find, With: words}}, alice, nil); err != nil {
					t.Fatal(err)
				}
			},
			settle: settleBrowserWrite,
		},
		{
			name:        "an upload",
			unheldParse: 1,
			write: func(t *testing.T, service *Service, id, words string) {
				t.Helper()
				markdown := strings.Replace(seed, "The server records a result.", words, 1)
				token := liveDocumentToken(t, service, id)
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := WriteDocumentText(ctx, service, id, markdown, alice, nil, false, token)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		for _, held := range []bool{true, false} {
			name := path.name + " with the earlier reads held"
			if !held {
				name = path.name + " with no read held"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, id := newTestService(t)
				seedServiceText(t, service, id, seed)
				path.write(t, service, id, "The server records a result, once.")
				if path.settle != nil {
					path.settle(t, service, id)
				}
				service.readings.take()
				// forget drops every held read just before the write that indexes the version.
				forget := func() {
					service.versionReads.mu.Lock()
					service.versionReads.entries = nil
					service.versionReads.order.Init()
					service.versionReads.mu.Unlock()
				}
				if !held && path.settle == nil {
					forget()
				}
				path.write(t, service, id, "The server records a result, twice.")
				if path.settle != nil {
					if !held {
						forget()
					}
					path.settle(t, service, id)
				}
				want := 0
				if !held {
					want = path.unheldParse
				}
				if readings := service.readings.take(); readings.Different == 0 || readings.Parses != want {
					t.Fatalf("the second write's block index answered %+v: want a block compared in place and %d versions parsed", readings, want)
				}
			})
		}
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
