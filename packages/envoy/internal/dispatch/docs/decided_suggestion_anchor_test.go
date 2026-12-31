package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestADecidedSuggestionThatTakesACommentsWordsNamesTheirBlockOnItsRow(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, decision := range []struct {
		name    string
		suggest func(t *testing.T, service *Service, artifactID string)
		decide  func(service *Service, artifactID string) error
	}{
		{"a replacement accepted", func(t *testing.T, service *Service, artifactID string) {
			spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
			if _, err := joinedMarkQuote(service, artifactID, spec, "The lone words stand", nil); err != nil {
				t.Fatal(err)
			}
		}, func(service *Service, artifactID string) error {
			return joinedAcceptSuggestion(service, artifactID, "s1", "Others stand", alice)
		}},
		{"an insertion rejected", func(t *testing.T, service *Service, artifactID string) {
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "The lone words stand", testInsertMarkAttrs("s1", "user:bob"))
		}, func(service *Service, artifactID string) error {
			return joinedRejectSuggestion(service, artifactID, "s1", alice)
		}},
	} {
		t.Run(decision.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Intro.\n\nThe lone words stand here.\n")
			block := liveTree(t, service, artifactID).Children[1].ID()
			comment := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-0000000000c1", "lone words")
			named := func() (id string) {
				if err := service.store.Pool.QueryRow(context.Background(), `select coalesce(anchor->>'block_id', '') from comments where id = $1`, comment).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			decision.suggest(t, service, artifactID)
			if _, err := service.store.Pool.Exec(context.Background(), `update comments set anchor = anchor - 'block_id' where id = $1`, comment); err != nil {
				t.Fatal(err)
			}
			if id := named(); id != "" {
				t.Fatalf("the comment's row names the block %q before the decision, want none", id)
			}

			if err := decision.decide(service, artifactID); err != nil {
				t.Fatal(err)
			}

			if orphaned, id := loadCommentAnchor(t, service, comment).Orphaned, named(); !orphaned || id != block {
				t.Errorf("after the decision that took its words the comment is orphaned=%t on the block %q, want it orphaned on %q", orphaned, id, block)
			}
		})
	}
}
