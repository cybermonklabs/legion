package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func factsVersionForTest(t *testing.T, q store.Queryer, document string) *int {
	t.Helper()
	var version *int
	if err := q.QueryRow(context.Background(), `select facts_version from document_block_versions where artifact_id = $1::uuid`, document).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func TestCompleteFactsClaimsFollowTheWinningFence(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"", "A document with no typed block.\n", deferredList(deferredItems)} {
		t.Run(fmt.Sprintf("bytes-%d", len(markdown)), func(t *testing.T) {
			database, service := blockIndexService(t)
			document := writeDocumentThroughTheRequestPath(t, service, database, "complete", markdown)
			if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
				t.Fatalf("complete version 1 claimed %v", got)
			}
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, oweDocumentIndexStatement, document, refs.BlockIndexMarkingRule); err != nil {
				t.Fatal(err)
			}
			if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
				t.Fatal("a metadata-only mark cleared actual complete facts")
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, refs.CompleteFactsStatement, document, 1, refs.BlockIndexMarkingRule); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, refs.RevisionFenceStatement, document, 1, 1).Scan(new(int)); err != nil {
				t.Fatal(err)
			}
			if got := factsVersionForTest(t, tx, document); got != nil {
				t.Fatalf("setter before the payment fence retained claim %d", *got)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
				t.Fatal("a rollback changed the claim")
			}
			settle(t, database, document)
			drainBlockIndex(t, service, "complete facts")
			if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
				t.Fatal("a complete maintenance pass failed to restore the claim")
			}
		})
	}
}

func TestTheFactsBackfillKeepsBothOldPaymentRaceOrders(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"payment", "mark"} {
		t.Run(first, func(t *testing.T) {
			database, service := blockIndexService(t)
			document := writeDocumentThroughTheRequestPath(t, service, database, "race", "The document.\n")
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `update document_block_versions set facts_version = null, version = null, store_owed_at = null where artifact_id = $1`, document); err != nil {
				t.Fatal(err)
			}
			mark := func() {
				if _, err := database.Pool.Exec(ctx, graphcensus.StaleBatchMarkStatement, []string{document}, refs.BlockIndexMarkingRule); err != nil {
					t.Fatal(err)
				}
			}
			pay := func() {
				if err := database.Pool.QueryRow(ctx, refs.RevisionFenceStatement, document, 1, 1).Scan(new(int)); err != nil {
					t.Fatal(err)
				}
			}
			if first == "payment" {
				pay()
				mark()
			} else {
				mark()
				pay()
			}
			var marked bool
			var rule int
			if err := database.Pool.QueryRow(ctx, `select store_owed_at is not null, store_owed_rule from document_block_versions where artifact_id = $1`, document).Scan(&marked, &rule); err != nil {
				t.Fatal(err)
			}
			if !marked || rule < 2 || factsVersionForTest(t, database.Pool, document) != nil {
				t.Fatalf("old payment lost complete-facts debt: marked=%t rule=%d", marked, rule)
			}
			settle(t, database, document)
			drainBlockIndex(t, service, "after old payment")
			if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
				t.Fatal("complete drain restored no claim")
			}
		})
	}
}

func TestFalseFenceAndWindowClearPreserveCompleteFacts(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := writeDocumentThroughTheRequestPath(t, service, database, "unchanged", "A document.\n")
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, refs.RevisionFenceStatement, document, 0, 1).Scan(new(int)); err != pgx.ErrNoRows {
		t.Fatalf("false conflict WHERE: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set windows_owed_at = null where artifact_id = $1`, document); err != nil {
		t.Fatal(err)
	}
	if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != 1 {
		t.Fatal("nonpayment changed the claim")
	}
}

func TestAnUnreadableMaintenancePassClaimsNoFactsAndStopsAfterOneRetry(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := writeDocumentThroughTheRequestPath(t, service, database, "unreadable", "A readable version.\n")
	ctx := context.Background()
	if err := service.InjectSchemaInvalidForTest(ctx, document); err != nil {
		t.Fatal(err)
	}
	if err := service.Evict(ctx, document); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, oweDocumentIndexStatement, document, refs.BlockIndexMarkingRule); err != nil {
		t.Fatal(err)
	}
	settle(t, database, document)
	if indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
		t.Fatalf("first unreadable pass: indexed=%t err=%v", indexed, err)
	}
	row := readFactsMark(t, database.Pool, document)
	if row.facts != nil || row.marked == nil || row.rule < refs.BlockIndexMarkingRule {
		t.Fatalf("first unreadable payment must clear the old claim and leave one rule-2 retry: %+v", row)
	}
	if indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
		t.Fatalf("unreadable retry: indexed=%t err=%v", indexed, err)
	}
	row = readFactsMark(t, database.Pool, document)
	if row.facts != nil || row.marked != nil {
		t.Fatalf("unreadable retry manufactured a claim or kept churning: %+v", row)
	}
}

func TestCompleteFactsNeedAReadableRenderingEvenWithoutTypedBlocks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		markdown string
		readable bool
	}{
		{"", true},
		{"A document with no typed block.\n", true},
		{":::callout{#b7 kind=\"note\" title=\"T\"}\n## Inside\n", false},
	} {
		_, readable := versionTree(nil, "readable-facts", test.markdown, nil)
		if readable != test.readable {
			t.Errorf("versionTree(%q) readable = %t, want %t", test.markdown, readable, test.readable)
		}
	}
}

func TestSkippedRequiredBlocksNeverClaimCompleteFacts(t *testing.T) {
	t.Parallel()
	longID := strings.Repeat("x", text.MaxBlockIDBytes+1)
	longSlug := func(room int) string {
		return strings.Repeat("x", refs.MaxBlockNodeBytes-room-len(graphstore.ArtifactRefKey("CORE-1", "CORE", "", "")))
	}
	requirement := func(id string) string {
		return ":::requirement{#" + id + "}\nRequired work.\n:::\n"
	}
	container := func(id string) string {
		return "::::callout{#" + id + " kind=\"note\" title=\"\"}\n" + requirement("r") + "::::\n"
	}
	for _, test := range []struct {
		name, slug, markdown string
		complete             bool
		// rank is r's canonical rank, counted among every rendered sibling; "" checks its type.
		rank string
		// later drops the over-bound block, so a partial document's next version is complete.
		later string
	}{
		{"typed-address", longSlug(1), requirement("r"), false, "", "No typed block.\n"},
		{"ancestor-address", longSlug(16), container(strings.Repeat("a", 32)), false, "", requirement("r")},
		{"typed-id", "typed-id", requirement(longID), false, "", requirement("r")},
		{"ancestor-id", "ancestor-id", container(longID), false, "", requirement("r")},
		{"skipped-sibling", "skipped-sibling", ":::callout{#" + longID + " kind=\"note\" title=\"\"}\nAside one.\n\nAside two.\n:::\n\n" + requirement("r"), true, "1", ""},
		{"empty", "empty-facts", "", true, "", ""},
		{"zero-typed-long-address", longSlug(1), "No typed block.\n", true, "", ""},
	} {
		for _, deferred := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deferred-%t", test.name, deferred), func(t *testing.T) {
				database, service := blockIndexService(t)
				markdown := test.markdown
				if deferred {
					markdown += "\n" + deferredList(deferredItems)
				}
				document := writeDocumentThroughTheRequestPath(t, service, database, test.slug, markdown)
				ctx := context.Background()
				if got := factsVersionForTest(t, database.Pool, document); (got != nil) != test.complete || got != nil && *got != 1 {
					t.Fatalf("accepting facts_version=%v, complete=%t", got, test.complete)
				}
				row := readFactsMark(t, database.Pool, document)
				if deferred != (row.version == nil) {
					t.Fatalf("deferred=%t indexed version=%v", deferred, row.version)
				}
				requireFact := func(stage string) {
					t.Helper()
					if test.rank == "" && !strings.HasPrefix(test.name, "ancestor-") {
						return
					}
					var refKey string
					if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
						t.Fatal(err)
					}
					kind, want := refs.ValueNodeType, "requirement"
					if test.rank != "" {
						kind, want = refs.ValueRank, test.rank
					}
					value, found, err := graphstore.CurrentValue(ctx, database.Pool, refs.BlockNodeKind, refs.BlockAddress(refKey, "r"), kind)
					if err != nil || !found || value != want {
						t.Fatalf("%s: r's %s = %q (found %t, %v), want %q", stage, kind, value, found, err, want)
					}
				}
				requireFact("accepting write")
				settle(t, database, document)
				if _, err := database.Pool.Exec(ctx, oweDocumentIndexStatement, document, refs.BlockIndexMarkingRule); err != nil {
					t.Fatal(err)
				}
				drainBlockIndex(t, service, "unsupported complete facts")
				row = readFactsMark(t, database.Pool, document)
				if (row.facts != nil) != test.complete || row.facts != nil && *row.facts != 1 || row.version == nil || *row.version != 1 {
					t.Fatalf("maintenance facts or legacy indexing disagree with complete=%t: %+v", test.complete, row)
				}
				requireFact("maintenance pass")
				rows, err := database.Pool.Query(ctx, graphcensus.StaleDocumentsStatement, "00000000-0000-0000-0000-000000000000", 100, refs.BlockIndexMarkingRule)
				if err != nil {
					t.Fatal(err)
				}
				owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || slices.Contains(owed, document) == test.complete {
					t.Fatalf("backfill documents=%v, complete=%t err=%v", owed, test.complete, err)
				}
				idle := func(stage string) {
					t.Helper()
					var owed bool
					if err := database.Pool.QueryRow(ctx, `
						select exists (select 1 from document_block_versions b
						               where b.artifact_id = $1 and (`+owedBlockIndexCondition+`))
					`, document, refs.BlockIndexMarkingRule).Scan(&owed); err != nil {
						t.Fatal(err)
					}
					if owed {
						t.Fatalf("%s: the reconciler still lists the document owed: %+v", stage, readFactsMark(t, database.Pool, document))
					}
					if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 0 || tick.OwedDocuments != 0 {
						t.Fatalf("%s: a further tick indexed %d document(s), %d owed after it", stage, tick.Documents, tick.OwedDocuments)
					}
				}
				idle("after the maintenance pass")
				if test.complete {
					return
				}
				if _, err := database.Pool.Exec(ctx, graphcensus.StaleBatchMarkStatement, []string{document}, refs.BlockIndexMarkingRule); err != nil {
					t.Fatal(err)
				}
				if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
					t.Fatalf("the backfill's mark took %d document pass(es), want exactly one", tick.Documents)
				}
				if row := readFactsMark(t, database.Pool, document); row.facts != nil {
					t.Fatalf("the pass after the backfill's mark claimed partial facts: %+v", row)
				}
				idle("after the backfill's pass")

				later := test.later
				if deferred {
					later += "\n" + deferredList(deferredItems)
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, _, err := lockArtifactOwner(joined, tx, document); err != nil {
					t.Fatal(err)
				}
				written, err := WriteDocumentText(joined, service, document, later, model.Actor{Kind: "user", ID: "alice"}, nil, false, nil)
				if err != nil {
					t.Fatalf("write the complete later version: %v", err)
				}
				event := appendDocumentEvent(t, ctx, tx, "artifact.version", versionEventPayload(t, document, test.slug+".md", written.Version.Number))
				if err := causeInWritePhase(joined, tx, written.Blocks, event); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				number := written.Version.Number
				if got := factsVersionForTest(t, database.Pool, document); got == nil || *got != number {
					t.Fatalf("the accepting write of complete version %d claimed %v", number, got)
				}
				settle(t, database, document)
				if _, err := database.Pool.Exec(ctx, oweDocumentIndexStatement, document, refs.BlockIndexMarkingRule); err != nil {
					t.Fatal(err)
				}
				drainBlockIndex(t, service, "complete later version")
				row = readFactsMark(t, database.Pool, document)
				if row.facts == nil || *row.facts != number || row.version == nil || *row.version != number || row.marked != nil {
					t.Fatalf("the maintenance pass of complete version %d left %+v", number, row)
				}
				if !strings.Contains(test.later, "{#r}") {
					return
				}
				var refKey string
				if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
					t.Fatal(err)
				}
				for kind, want := range map[string]string{refs.ValueNodeType: "requirement", refs.ValueRank: "0"} {
					value, found, err := graphstore.CurrentValue(ctx, database.Pool, refs.BlockNodeKind, refs.BlockAddress(refKey, "r"), kind)
					if err != nil || !found || value != want {
						t.Fatalf("restored claim at version %d: r's %s = %q (found %t, %v), want %q", number, kind, value, found, err, want)
					}
				}
			})
		}
	}
}
