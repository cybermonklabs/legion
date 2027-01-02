package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const askStateSpec = "Context.\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

func answeredInItsVersion(t *testing.T) (service *Service, artifactID string, version int) {
	t.Helper()
	service, artifactID = newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec)
	settleCurrentGeneration(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)
	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	settleCurrentGeneration(t, service, artifactID)
	version = latestVersionNumber(t, service, artifactID)
	if version != before+1 || !strings.Contains(latestVersionMarkdown(t, service, artifactID), ` state="answered" answered_by="alice"`) {
		t.Fatalf("version %d after version %d holds\n%s\nwant a version of its own for the answer, which holds its state",
			version, before, latestVersionMarkdown(t, service, artifactID))
	}
	return service, artifactID, version
}

func takeAskStateOffTheLiveText(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		withoutStoredAskAttributes(firstAsk(tree))
		return tree
	})
	if live := liveMarkdownOf(t, service, artifactID); live != askStateSpec {
		t.Fatalf("the live text reads\n%s\nwant no state on its question", live)
	}
}

func requireSavedAt(t *testing.T, service *Service, artifactID string, version int) {
	t.Helper()
	ctx := context.Background()
	if changed, err := service.ChangedSinceVersion(ctx, artifactID, liveMarkdownOf(t, service, artifactID)); err != nil || changed {
		t.Errorf("the live text reads as changed since version %d: %t (%v), want the version to hold it", version, changed, err)
	}
	for _, save := range []struct {
		name string
		run  func()
	}{
		{"a save", func() {
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
				return err
			}); err != nil {
				t.Fatalf("save the document: %v", err)
			}
		}},
		{"a settlement", func() { settleCurrentGeneration(t, service, artifactID) }},
	} {
		save.run()
		if latest := latestVersionNumber(t, service, artifactID); latest != version {
			t.Errorf("%s left version %d, want version %d and no other for a state alone; it holds\n%s",
				save.name, latest, version, latestVersionMarkdown(t, service, artifactID))
		}
	}
}

func TestAVersionWithTheStateOfAQuestionHoldsTheTextWithoutIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	takeAskStateOffTheLiveText(t, service, artifactID)
	requireSavedAt(t, service, artifactID, version)
}

func TestAVersionWithoutTheStateOfAQuestionHoldsTheTextThatKeptIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, created_at = now() + 2 * $4::interval where artifact_id = $1 and number = $3`,
		artifactID, askStateSpec, version, answerCommitSlack); err != nil {
		t.Fatalf("store the version without the state: %v", err)
	}
	requireSavedAt(t, service, artifactID, version)
}

func TestAReopeningAfterAnAnswerSavesAVersionOfItsOwn(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	reopenBlockAsk(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != version+1 {
		t.Errorf("the reopening left version %d, want version %d; it holds\n%s", latest, version+1, latestVersionMarkdown(t, service, artifactID))
	}
}

func TestTheStateOfAQuestionAloneChangesNoBlockOfTheIndex(t *testing.T) {
	t.Parallel()
	const nested = "- The item of a question.\n\n  :::ask{#nested urgency=\"med\" multiple=\"false\"}\n  Which order?\n  :::\n"
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec+"\n"+nested)
	settleCurrentGeneration(t, service, artifactID)
	first := latestVersionNumber(t, service, artifactID)
	requireChangedSince := func(after string, want ...string) {
		t.Helper()
		rows, err := service.store.Pool.Query(context.Background(), `
			select type from document_blocks where artifact_id = $1 and changed_version > $2 order by position`, artifactID, first)
		if err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		if !slices.Equal(changed, want) {
			t.Errorf("after %s, the blocks changed since version %d are %v, want %v", after, first, changed, want)
		}
	}
	requireStoredSum := func(after string) {
		t.Helper()
		markdown := latestVersionMarkdown(t, service, artifactID)
		opening := strings.Index(markdown, ":::ask{#region ")
		question := markdown[opening : opening+strings.Index(markdown[opening:], "\n:::\n")+len("\n:::")]
		var sum string
		if err := service.store.Pool.QueryRow(context.Background(), `
			select text_sha256 from document_blocks where artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&sum); err != nil {
			t.Fatalf("read the row of the question: %v", err)
		}
		if want := refs.BlockTextSum(question); sum != want {
			t.Errorf("after %s, the index holds the sum %s of the question, want %s, the sum of its whole text, with which v91.0.0 compares:\n%s", after, sum, want, question)
		}
	}
	requireChangedSince("the first version")

	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	answerBlockAs(t, service, artifactID, "nested", "alice", nil)
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); strings.Count(latest, ` state="answered"`) != 2 {
		t.Fatalf("the latest version holds\n%s\nwant the state of both answers", latest)
	}
	requireChangedSince("two answers")
	requireStoredSum("two answers")

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Another context."
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	requireChangedSince("an edit of a paragraph", "paragraph")
	requireStoredSum("an edit of a paragraph")
}
