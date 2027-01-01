package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheRoomKeepsTheMarksOfAWordThatALaterUpdateBrings(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]string{
		"a room loaded from a stored history": "**ab** rest\n",
		"a room loaded with a blank document": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, held)
			server := newTestServer(t, service)
			connectWriter(t, server.URL, artifactID, "alice")
			agent := model.Actor{Kind: "session", ID: "the-agent"}
			if held == "" {
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "start", Markdown: "**ab** rest"}}, agent, nil); err != nil {
					t.Fatalf("write the word: %v", err)
				}
			}

			if err := joinedWrite(service, func(ctx context.Context) error {
				for _, op := range []model.EditOp{
					{Op: "replace", Find: "**ab** rest", With: "cd rest"},
					{Op: "replace", Find: "cd rest", With: "**cd** rest"},
				} {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, agent, nil); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("one write of two operations: %v", err)
			}

			const want = "**cd** rest\n"
			if got := roomMarkdown(t, service, artifactID); got != want {
				t.Errorf("the room holds %q, want %q", got, want)
			}
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict the room: %v", err)
			}
			if got, err := service.Text(context.Background(), artifactID); err != nil || got != want {
				t.Errorf("the stored document is %q (%v), want %q", got, err, want)
			}
		})
	}
}
