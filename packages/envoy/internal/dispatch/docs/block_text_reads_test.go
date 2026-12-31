package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// TestEachReadOfABlockTextAnswersItsVersion holds each statement of this package that asks
// document_block_history (refstest.HoldBlockTextReads). Beside the seeded items the document holds
// two plan tasks: one that version 3 dropped, version 4 brought back and version 5 edited, and one
// of the longest id, which version 2 wrote. Version 2 made a check a plan task and a plan task a
// check, so the opening of another version than the one asked for settles one of the two.
func TestEachReadOfABlockTextAnswersItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	document, returned, long, became, ceased := documents[0], "returned", strings.Repeat("l", 256), "became", "ceased"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into document_block_texts (artifact_id, block_id, version, text)
		values ($1, $2, 1, $4), ($1, $2, 3, null), ($1, $2, 4, $4), ($1, $2, 5, $4 || ' '), ($1, $3, 2, $5),
		       ($1, $6, 1, ':::check{#' || $6 || E'}\nRead it.\n:::'), ($1, $6, 2, ':::plan_task{#' || $6 || E'}\nBuild it.\n:::'),
		       ($1, $7, 1, ':::plan_task{#' || $7 || E'}\nBuild it.\n:::'), ($1, $7, 2, ':::check{#' || $7 || E'}\nRead it.\n:::')`,
		document.ID, returned, long, ":::plan_task{#"+returned+" size=\"5\"}\nBuild it.\n:::", ":::plan_task{#"+long+"}\nBuild it.\n:::", became, ceased); err != nil {
		t.Fatalf("seed the typed blocks: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update artifact_versions set authors = jsonb_build_array(jsonb_build_object('kind', 'session', 'id', 'writer-of-' || number))
		where artifact_id = $1`, document.ID); err != nil {
		t.Fatalf("give each version a session of its own: %v", err)
	}
	dropped := refstest.SeededItem(8)
	runOf := func(id string) func(context.Context, *explaintest.RecordedTx) (string, error) {
		return func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
			starts := map[string]int{id: refstest.SeededVersions}
			settled, err := extendTaskRunsFromBlockIndex(ctx, tx, document.ID, refstest.SeededVersions, starts)
			return fmt.Sprintf("settled %t, %s from version %d", settled, id, starts[id]), err
		}
	}
	refstest.HoldBlockTextReads(t, database, documents, func(int) []refstest.BlockTextRead {
		return []refstest.BlockTextRead{
			{
				Name: "firstVersionAuthors",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					authors, err := firstVersionAuthors(ctx, tx, document.ID, []string{dropped, long})
					return fmt.Sprintf("%s by %s, the longest id by %s", dropped, authors[dropped].ID, authors[long].ID), err
				},
				Want: dropped + " by writer-of-1, the longest id by writer-of-2",
			},
			{
				Name: "extendTaskRunsFromBlockIndex",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					starts := map[string]int{returned: refstest.SeededVersions, long: refstest.SeededVersions}
					settled, err := extendTaskRunsFromBlockIndex(ctx, tx, document.ID, refstest.SeededVersions, starts)
					return fmt.Sprintf("settled %t, %s from version %d, the longest id from version %d",
						settled, returned, starts[returned], starts[long]), err
				},
				Want: "settled true, returned from version 4, the longest id from version 2",
				Takes: []string{
					refstest.TakeOpening(returned, 1), refstest.TakeOpening(returned, 4), refstest.TakeOpening(returned, 5),
					refstest.TakeOpening(long, 2),
				},
			},
			{
				Name:  "extendTaskRunsFromBlockIndex of a check that became a plan task",
				Read:  runOf(became),
				Want:  fmt.Sprintf("settled false, %s from version %d", became, refstest.SeededVersions),
				Takes: []string{refstest.TakeOpening(became, 1), refstest.TakeOpening(became, 2)},
			},
			{
				Name:  "extendTaskRunsFromBlockIndex of a plan task that became a check",
				Read:  runOf(ceased),
				Want:  fmt.Sprintf("settled false, %s from version %d", ceased, refstest.SeededVersions),
				Takes: []string{refstest.TakeOpening(ceased, 1), refstest.TakeOpening(ceased, 2)},
			},
		}
	})
}
