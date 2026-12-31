package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// TestTheGrowthReportTakesNoTextOfABlock holds the two statements of the growth report that ask
// document_block_history (refstest.HoldBlockTextReads), over the versions of one document, the only
// one written inside the window: the counts take nothing of a row, and the replay of the moved
// parents takes each digest once.
func TestTheGrowthReportTakesNoTextOfABlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	document := documents[0]
	if _, err := database.Pool.Exec(t.Context(), `
		update artifact_versions set created_at = now() - interval '1 year' where artifact_id <> $1`, document.ID); err != nil {
		t.Fatalf("take the other documents out of the window: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `analyze artifact_versions`); err != nil {
		t.Fatalf("analyze the versions: %v", err)
	}
	form, err := versions.ReadForm(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the form of the versions: %v", err)
	}
	var counts, names []string
	for _, kind := range storeKinds() {
		if slices.Contains([]string{"block", "block_restored", "block_gone", "block_text"}, kind.Name) {
			counts, names = append(counts, kind.count), append(names, kind.Name)
		}
	}
	refstest.HoldBlockTextReads(t, database, documents[:1], func(latest int) []refstest.BlockTextRead {
		var restored, gone, texts int
		var changes, takes []string
		changed := func(block string, version, before int, text func(at int) string) {
			digest := func(at int) string {
				if at == 0 || text(at) == "" {
					return "none"
				}
				return refs.BlockTextSum(text(at))
			}
			changes = append(changes, fmt.Sprintf("%s@%d: %s after %s", block, version, digest(version), digest(before)))
			if text(version) == "" {
				gone++
				return
			}
			texts++
			takes = append(takes, refstest.TakeDigest(block, version))
			if before > 0 && text(before) == "" {
				restored++
			}
		}
		for version := 1; version <= latest; version++ {
			changed(refstest.SeededList, version, version-1, document.List)
			for n := 1; n <= refstest.SeededItems; n++ {
				if refstest.SeededWriter(n, version) != version {
					continue
				}
				before := 0
				if version > 1 {
					before = refstest.SeededWriter(n, version-1)
				}
				changed(refstest.SeededItem(n), version, before, func(at int) string { return document.Item(n, at) })
			}
		}
		slices.Sort(changes)
		return []refstest.BlockTextRead{
			{
				Name: "the counts of the block terms",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					counted := make([]int, len(counts))
					targets := make([]any, len(counts))
					for index := range counted {
						targets[index] = &counted[index]
					}
					err := tx.QueryRow(ctx, sizingWritesWith+" select "+strings.Join(counts, ", ")).Scan(targets...)
					return fmt.Sprintf("%v %v", names, counted), err
				},
				Want:       fmt.Sprintf("[block block_restored block_gone block_text] [%d %d %d %d]", 1+refstest.SeededItems, restored, gone, texts),
				OfTheStore: true,
			},
			{
				Name: "replayVersionsQuery",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					rows, err := tx.Query(ctx, replayVersionsQuery(form))
					if err != nil {
						return "", err
					}
					var lines []string
					var version, part int
					var block, digest, before *string
					_, err = pgx.ForEachRow(rows, []any{nil, &version, &part, nil, nil, nil, &block, &digest, &before}, func() error {
						if part == 0 {
							lines = append(lines, fmt.Sprintf("%s@%d: %s after %s", *block, version, orNone(digest), orNone(before)))
						}
						return nil
					})
					slices.Sort(lines)
					return strings.Join(lines, "\n"), err
				},
				Want:       strings.Join(changes, "\n"),
				Takes:      takes,
				OfTheStore: true,
			},
		}
	})
}

func TestTheGrowthReportSaysThatTheDatabaseIsNotMigrated(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `drop view document_block_history`); err != nil {
		t.Fatalf("take the view out: %v", err)
	}
	if _, err := StoreCensus(t.Context(), database.Pool.Config().ConnString(), true, nil); !errors.Is(err, errNoBlockHistory) {
		t.Errorf("the growth report of a database with no document_block_history ends with %v, want %v", err, errNoBlockHistory)
	}
}

func orNone(digest *string) string {
	if digest == nil {
		return "none"
	}
	return *digest
}
