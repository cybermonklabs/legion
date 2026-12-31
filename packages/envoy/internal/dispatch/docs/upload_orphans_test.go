package docs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAnUploadLogsOnlyTheOrphansOfBlocksItsBoundLeavesUnread(t *testing.T) {
	t.Parallel()
	equal := strings.Repeat("Same.\n\n", 3_000)
	fewer := strings.Repeat("Same.\n\n", 2_999)
	table := "| A | B |\n| --- | --- |\n| 0 | 0 |\n\n"
	edited := "| A | B |\n| --- | --- |\n| 0 | 1 |\n\n"
	const outside = ":::callout{#outside}\nOutside deleted.\n\nOutside retained.\n:::\n"
	const keptOutside = ":::callout{#outside}\nOutside retained.\n:::\n"
	for _, row := range []struct {
		name, live, upload, inside string
		orphans                    int
	}{
		{
			name:   "fallen-back part",
			live:   "Start unique.\n\n" + equal + "Middle unique.\n\n" + equal + "End unique.\n\n",
			upload: "End unique.\n\n" + fewer + "Middle unique.\n\n" + equal + "Start unique.\n\n",
			inside: "Same.", orphans: 2,
		},
		{
			name:   "degraded part",
			live:   "Alpha unique.\n\n" + strings.Repeat(table, 9) + "Omega unique.\n\n",
			upload: "Omega unique.\n\n" + table + strings.Repeat(edited, 8) + "Alpha unique.\n\n",
			inside: "0", orphans: 2,
		},
		{
			name: "under the bound",
			live: "Kept paragraph.\n\n", upload: "Kept paragraph.\n\n",
			inside: "Kept paragraph.", orphans: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs, _ := testLogger(slog.LevelInfo)
			logger := slog.New(slog.NewJSONHandler(logs, nil))
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, row.live+outside)
			ids := []string{uploadCommentID(0), uploadCommentID(1), uploadCommentID(2)}
			var insideBlock string
			for index, quote := range []string{row.inside, "Outside deleted."} {
				occurrence := 0
				anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
					Kind: MarkComment, ID: ids[index], By: model.Actor{Kind: "user", ID: "alice"},
				}, quote, &occurrence)
				if err != nil {
					t.Fatalf("anchor comment %d: %v", index, err)
				}
				if index == 0 {
					insideBlock = anchored.BlockID
				}
				encoded, err := json.Marshal(map[string]any{
					"artifact_id": artifactID, "mark_id": ids[index], "version": 1,
					"quote": quote, "orphaned": false, "block_id": anchored.BlockID,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := service.store.Pool.Exec(context.Background(), `
					insert into comments (id, issue_key, author, body, anchor)
					values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
				`, ids[index], encoded); err != nil {
					t.Fatal(err)
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			markless, err := json.Marshal(map[string]any{
				"artifact_id": artifactID, "mark_id": ids[2], "version": 1,
				"quote": row.inside, "orphaned": true, "block_id": insideBlock,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.store.Pool.Exec(context.Background(), `
				insert into comments (id, issue_key, author, body, anchor)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Orphaned comment', $2)
			`, ids[2], markless); err != nil {
				t.Fatal(err)
			}
			start := logs.Len()
			if _, err := joinedReplaceText(service, artifactID, row.upload+keptOutside, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("upload: %v", err)
			}
			counts := loggedOrphanCounts(logs.String()[start:], artifactID)
			if len(counts) != 1 || counts[0] != row.orphans {
				t.Errorf("upload's orphan counts = %v, want exactly [%d]", counts, row.orphans)
			}
			settleCurrentGeneration(t, service, artifactID)
			for index, id := range ids {
				wantOrphaned := index > 0 || row.orphans > 0
				if anchor := loadCommentAnchor(t, service, id); anchor.Orphaned != wantOrphaned {
					t.Errorf("comment %d orphaned = %t, want %t", index, anchor.Orphaned, wantOrphaned)
				}
			}
		})
	}
}

func TestAnUploadWhoseTransactionRollsBackLogsNoOrphanCount(t *testing.T) {
	t.Parallel()
	logs, _ := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, slog.New(slog.NewJSONHandler(logs, nil)))
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Kept paragraph.\n")
	precondition := liveDocumentToken(t, service, artifactID)
	start := logs.Len()
	refused := errors.New("the caller refuses the transaction after the upload")
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ReplaceText(ctx, artifactID, "Changed paragraph.\n", model.Actor{Kind: "user", ID: "alice"}, precondition); err != nil {
			return err
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("the rolled-back upload = %v, want the caller's refusal", err)
	}
	if counts := loggedOrphanCounts(logs.String()[start:], artifactID); len(counts) != 0 {
		t.Errorf("the rolled-back upload logged the orphan counts %v, want none", counts)
	}
}

func loggedOrphanCounts(logs, artifactID string) []int {
	var counts []int
	for line := range strings.Lines(logs) {
		var logged struct {
			Artifact string `json:"artifact"`
			Orphans  *int   `json:"orphans"`
		}
		if err := json.Unmarshal([]byte(line), &logged); err == nil && logged.Artifact == artifactID && logged.Orphans != nil {
			counts = append(counts, *logged.Orphans)
		}
	}
	return counts
}
