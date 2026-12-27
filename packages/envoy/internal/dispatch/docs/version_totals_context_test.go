package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func totalsTaskSchema(t *testing.T, staged bool) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "plan_task" {
			schema.Types[index].CreatableSince = schema.Version
			if staged {
				schema.Types[index].CreatableSince++
			}
		}
	}
	return schema
}

func totalsContextSeed(t *testing.T, markdown string) (*Service, string, *pmdoc.Node) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	service, artifactID := editCostTreeRoom(t, tree)
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	tree = persistedProofTree(t, service.store, artifactID)
	closeDocumentRoom(t, service, artifactID)
	return service, artifactID, tree
}

func totalsContextReference(t *testing.T, schema pmdoc.SchemaContext, tree *pmdoc.Node) (string, pmdoc.DocumentTotals) {
	t.Helper()
	markdown, _, layout, err := schema.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := layout.MeasureBlocks(markdown, schemaTreeReader(tree)); err != nil {
		t.Fatal(err)
	}
	totals, held := layout.DocumentTotals()
	if !held {
		t.Fatal("the whole current-context reference holds no totals")
	}
	return markdown, totals
}

//nolint:paralleltest // Each arm changes the process-wide creation rule.
func TestPersistedTotalsTighteningUsesMeasuredContext(t *testing.T) {
	for _, arm := range []string{"retained-old-row", "current-row", "absent-element"} {
		t.Run(arm, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
			text := "Intro paragraph.\n\nTarget paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n"
			if arm == "absent-element" {
				text = "Intro paragraph.\n\nTarget paragraph.\n\nUnrelated paragraph.\n"
			}
			service, artifactID, tree := totalsContextSeed(t, text)
			old := pmdoc.CurrentSchemaContext()
			if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
				t.Fatal(err)
			}
			current := pmdoc.CurrentSchemaContext()
			markdown, wantTotals := totalsContextReference(t, current, tree)
			if old.EqualEffective(current) {
				t.Fatal("the fixture did not change effective context")
			}
			if arm == "current-row" {
				storeTotalsRow(t, service.store.Pool, artifactID, markdown, wantTotals)
			}
			read, err := readLoadTotals(t.Context(), service.store.Pool, artifactID, markdown, current)
			if err != nil {
				t.Fatal(err)
			}
			if arm == "current-row" && (read.own == nil || !reflect.DeepEqual(*read.own, wantTotals)) || arm != "current-row" && read.own != nil {
				t.Fatalf("lookup selected another context's totals: %+v", read.own)
			}
			ops := []model.EditOp{{Op: "retype", Block: tree.Children[1].ID(), Type: "plan_task"}}
			_, wantMarkdown, wantErr := editCostAnswerOf(t, tree, ops...)
			seedNumber := latestVersionNumber(t, service, artifactID)
			var loaded pmdoc.DocumentTotals
			var held, cold bool
			err = joinedWrite(service, func(ctx context.Context) error {
				outcome, err := service.ApplyOps(ctx, artifactID, ops, editCostActor, nil)
				if write := joinedLiveWrite(ctx, artifactID); write != nil && write.pointRendering != nil {
					cold = write.cold
					loaded, held = write.pointRendering.currentLayout().DocumentTotals()
				}
				if err != nil {
					return err
				}
				if !outcome.Changed {
					return errors.New("the retype edit reported success without changing the target")
				}
				_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
				return err
			})
			if !cold || !held || !reflect.DeepEqual(loaded, wantTotals) {
				t.Fatalf("cold=%t held=%t loaded=%+v; whole current-context totals=%+v", cold, held, loaded, wantTotals)
			}
			if arm == "absent-element" {
				var invalid *ErrInvalidOp
				if wantErr == nil || !errors.As(err, &invalid) || !strings.Contains(err.Error(), "cannot write it yet") {
					t.Fatalf("absent-element refusal=%v; whole reference=%v", err, wantErr)
				}
				if latestVersionNumber(t, service, artifactID) != seedNumber || documentText(t, service, artifactID) != markdown {
					t.Fatal("refused creation changed the document")
				}
				return
			}
			if wantErr != nil || err != nil || documentText(t, service, artifactID) != wantMarkdown {
				t.Fatalf("sparse edit=%v; whole current-context reference=%v", err, wantErr)
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatal("the service recorded no edit work")
			}
			owed := 0
			for _, whole := range work.Whole {
				if whole.Cause == wholeCauseOwedIndex {
					owed++
				}
			}
			wantOwed := 1
			if arm == "current-row" {
				wantOwed = 0
			}
			if owed != wantOwed {
				t.Fatalf("load initialization recorded %d owed-index paths, want %d: %+v", owed, wantOwed, work.Whole)
			}
		})
	}
}

//nolint:paralleltest // It loosens the process-wide creation rule after indexing.
func TestPersistedTotalsLooseningAndEqualReinstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID, tree := totalsContextSeed(t, "Target paragraph.\n\n:::plan_task{#held}\nAlready here with <!-- parser probe -->.\n:::\n")
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
		t.Fatal(err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	markdown, _ := totalsContextReference(t, pmdoc.CurrentSchemaContext(), tree)
	if _, err := recordVersionTotals(t.Context(), tx, artifactID, latestVersionNumber(t, service, artifactID), markdown, tree, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, false)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.CurrentSchemaContext()
	_, want := totalsContextReference(t, current, tree)
	ops := []model.EditOp{{Op: "retype", Block: tree.Children[0].ID(), Type: "plan_task"}}
	_, wantMarkdown, wantErr := editCostAnswerOf(t, tree, ops...)
	if wantErr != nil {
		t.Fatalf("the whole current-context loosening reference refused: %v", wantErr)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		outcome, err := service.ApplyOps(ctx, artifactID, ops, editCostActor, nil)
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil || write.pointRendering == nil {
			t.Fatal("the cold write retained no load rendering")
		}
		if got, held := write.pointRendering.currentLayout().DocumentTotals(); !held || !reflect.DeepEqual(got, want) {
			t.Fatalf("loosened load=%+v (%t), want %+v", got, held, want)
		}
		if err != nil {
			return err
		}
		if !outcome.Changed {
			return errors.New("the loosened retype edit reported success without changing the target")
		}
		_, err = service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	markdown = documentText(t, service, artifactID)
	if markdown != wantMarkdown {
		t.Fatalf("loosened edit stored %q, want whole current-context %q", markdown, wantMarkdown)
	}
	loaded, err := service.loadStoredDocument(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	currentTree, err := treeOfSchema(loaded.Doc, current)
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := layoutRenderingForSchema(current, currentTree)
	if err != nil {
		t.Fatal(err)
	}
	before := pmdoc.ParseWork()
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, false)); err != nil {
		t.Fatal(err)
	}
	_, _, parses := pmdoc.RenderActivityForTest(func() {
		rendering, err = service.roomTotalsOf(t.Context(), service.store.Pool, artifactID, loaded.Doc, currentTree, rendering)
	})
	if err != nil || parses != 0 || pmdoc.ParseWork() != before || !rendering.currentLayout().HoldsDocumentTotals() || rendering.markdown != markdown {
		t.Fatalf("matched/equal load reparsed or lost totals: %v", err)
	}
}

//nolint:paralleltest // It changes the process-wide context after storing a version's totals.
func TestPersistedTotalsLatestDeltaMismatch(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#held}\nAlready here.\n:::\n\nTarget paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	loaded, err := service.loadStoredDocument(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, loaded.Doc, func(tree *pmdoc.Node) {
		tree.Children[1].Children[0].Text = "Changed browser paragraph."
	})
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.CurrentSchemaContext()
	tree, err := treeOfSchema(loaded.Doc, current)
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := layoutRenderingForSchema(current, tree)
	if err != nil {
		t.Fatal(err)
	}
	_, want := totalsContextReference(t, current, tree)
	read, err := readLoadTotals(t.Context(), service.store.Pool, artifactID, rendering.markdown, current)
	if err != nil || read.own != nil || read.latest.totals != nil {
		t.Fatalf("latest-version delta selected old-context totals: %+v, %v", read, err)
	}
	err = joinedWrite(service, func(ctx context.Context) error {
		rendering = service.loadRendering(ctx, &liveWrite{artifactID: artifactID, private: loaded.Doc, cold: true})
		if rendering == nil {
			t.Fatal("the owned cold-load boundary returned no rendering")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, held := rendering.currentLayout().DocumentTotals()
	if !held || !reflect.DeepEqual(got, want) || got.Uncreatable != 1 {
		t.Fatalf("mismatched latest delta=%+v (%t), want exact whole-current-context %+v", got, held, want)
	}
}

//nolint:paralleltest // It publishes while an old measured row waits for SQL consumption.
func TestPersistedTotalsQueuedWriteKeepsMeasuredProvenance(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID, tree := totalsContextSeed(t, "Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	old := pmdoc.CurrentSchemaContext()
	markdown, _, layout, err := old.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	layout, err = layout.WithMeasuredTotals(markdown, schemaTreeReader(tree))
	if err != nil {
		t.Fatal(err)
	}
	row, err := versionTotalsRowOf(artifactID, latestVersionNumber(t, service, artifactID), markdown, layout)
	if err != nil || row == nil {
		t.Fatalf("prepare measured SQL row: %v", err)
	}
	if err := deleteTreeTotals(t, service.store.Pool, artifactID); err != nil {
		t.Fatal(err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	joined, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := ledger.Queue(func(batch *store.WriteBatch) error {
		batch.Queue("store measured totals after publication", versionTotalsInsert, row.appendArgs(make([]any, 0, 7), artifactID, latestVersionNumber(t, service, artifactID))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(joined); err != nil {
		t.Fatal(err)
	}
	_, heldOld, err := readStoredTotals(t.Context(), service.store.Pool, artifactID, markdown, old)
	if err != nil || !heldOld {
		t.Fatalf("queued write lost its measured provenance: %v", err)
	}
	_, heldCurrent, err := readStoredTotals(t.Context(), service.store.Pool, artifactID, markdown, pmdoc.CurrentSchemaContext())
	if err != nil || heldCurrent {
		t.Fatalf("queued write falsely claimed ambient provenance: held=%t, %v", heldCurrent, err)
	}
}

//nolint:paralleltest // It loads indexed and genuinely unindexed sources during a pending install.
func TestPersistedTotalsTransitionOverlapAndUnindexedPreservation(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID, tree := totalsContextSeed(t, "Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	blocker := pmdoc.BeginSchemaUse()
	defer blocker.Close()
	installed := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changed := totalsTaskSchema(t, true)
	go func() { installed <- pmdoc.InstallContext(ctx, changed) }()
	testwait.UntilBeforeAnswer(t, "announced totals context", "schema publication", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced
	})
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	rendering, err := layoutRenderingForSchema(production.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := service.loadStoredDocument(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if err := production.PrepareRendering(t.Context(), rendering.schema, schemaTreeReader(tree)); err != nil {
		t.Fatal(err)
	}
	rendering, err = service.roomTotalsOf(t.Context(), service.store.Pool, artifactID, loaded.Doc, tree, rendering)
	if err != nil {
		t.Fatal(err)
	}
	if err := production.PrepareRendering(t.Context(), rendering.schema, schemaTreeReader(tree)); err != nil {
		t.Fatal(err)
	}
	blocker.Close()
	if err := testwait.Receive(t, "publication beside the later totals producer", installed); err != nil {
		t.Fatal(err)
	}
	_, want := totalsContextReference(t, pmdoc.CurrentSchemaContext(), tree)
	if got, held := rendering.currentLayout().DocumentTotals(); !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("pending candidate inherited old totals: %+v (%t), want %+v", got, held, want)
	}
	if _, err := service.store.Pool.Exec(t.Context(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.store.Pool.Exec(t.Context(), `update document_block_versions set version = null where artifact_id = $1`, artifactID); err != nil {
		t.Fatal(err)
	}
	unindexed, err := layoutRenderingForSchema(pmdoc.CurrentSchemaContext(), tree)
	if err != nil {
		t.Fatal(err)
	}
	unindexed, err = service.roomTotalsOf(t.Context(), service.store.Pool, artifactID, loaded.Doc, tree, unindexed)
	if err != nil {
		t.Fatal(err)
	}
	if _, held := unindexed.currentLayout().DocumentTotals(); held || unindexed.totalsCause != "" {
		t.Fatal("genuinely unindexed source no longer preserves its owed-index path")
	}
}

//nolint:paralleltest // It runs one backfill service across two effective schema contexts.
func TestPersistedTotalsBackfillCompletionIsPerContext(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID, tree := totalsContextSeed(t, "Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	if tick := reconcileBlockIndex(t, service, ""); tick.Totals != 0 {
		t.Fatalf("matched context unexpectedly backfilled %d documents", tick.Totals)
	}
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Totals != 1 {
		t.Fatalf("new context backfilled %d documents, want one", tick.Totals)
	}
	markdown, want := totalsContextReference(t, pmdoc.CurrentSchemaContext(), tree)
	if got, held := storedTotals(t, service, artifactID, markdown); !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("new-context backfill=%+v (%t), want %+v", got, held, want)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Totals != 0 {
		t.Fatalf("completed context repeated %d measurements", tick.Totals)
	}
}

//nolint:paralleltest // It changes a resident holder's content rule after its stored totals load.
func TestPersistedTotalsResidentRefreshRecomputesNonStagedFields(t *testing.T) {
	pmdoctest.UseBlockSchema(t, lifecycleCalloutSchema(t, false))
	tree, err := pmdoc.Parse(":::callout{#box}\n| A | B |\n| --- | --- |\n| One | Two |\n:::\n\nUnrelated.\n")
	if err != nil {
		t.Fatal(err)
	}
	table := tree.Children[0].Children[0]
	table.Children[1].Children = table.Children[1].Children[:1]
	service, artifactID := editCostTreeRoom(t, tree)
	indexSeededVersion(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	room := service.renderingOf(service.srv.GetDoc(artifactID))
	before, held := room.rendering.currentLayout().DocumentTotals()
	if !held || before.Unrenderable != 0 {
		t.Fatalf("the resident source retained no renderable totals: %+v (%t)", before, held)
	}
	if err := pmdoc.InstallContext(t.Context(), lifecycleCalloutSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	after, held := room.rendering.currentLayout().DocumentTotals()
	if !held || after.Unrenderable != 1 || after.NotReadingBack != 1 || after.Uncreatable != before.Uncreatable {
		t.Fatalf("candidate retained stale non-staged parser fields: before=%+v after=%+v held=%t", before, after, held)
	}
}

//nolint:paralleltest // It changes the process-wide context without changing its version integer.
func TestPersistedTotalsOwnedLoadStoresContextOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	tree, err := pmdoc.Parse("Intro.\n\n| A | B |\n| --- | --- |\n| One | Two |\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	table := tree.Children[1]
	table.Children[1].Children = table.Children[1].Children[:1]
	service, artifactID := editCostTreeRoom(t, tree)
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	tree = persistedProofTree(t, service.store, artifactID)
	closeDocumentRoom(t, service, artifactID)
	old := pmdoc.CurrentSchemaContext()
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.CurrentSchemaContext()
	if old.Version() != current.Version() || old.EqualEffective(current) {
		t.Fatal("the fixture did not change context at the same schema version")
	}
	markdown, want := totalsContextReference(t, current, tree)
	if want.ReadWritten == 0 || want.Uncreatable != 1 {
		t.Fatalf("the fixture lacks padded-table or staged-holder evidence: %+v", want)
	}
	service.startBlockWork()
	var first *layoutRendering
	if err := joinedWrite(service, func(ctx context.Context) error {
		write, err := service.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
		if err != nil {
			return err
		}
		if err := service.openWrite(ctx, write); err != nil {
			return err
		}
		if !write.cold || write.pointRendering == nil {
			return errors.New("the committed initialization did not use a cold owned load")
		}
		first = write.pointRendering
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, held := first.currentLayout().DocumentTotals(); !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("owned-load totals=%+v (%t), want exact current totals %+v", got, held, want)
	}
	got, held, err := readStoredTotals(t.Context(), service.store.Pool, artifactID, markdown, current)
	if err != nil || !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("committed context totals=%+v (%t), want %+v; error=%v", got, held, want, err)
	}
	work, recorded := readBlockWork(t, service)
	if !recorded {
		t.Fatal("the service recorded no load work")
	}
	owed := 0
	for _, whole := range work.Whole {
		switch whole.Cause {
		case wholeCauseOwedIndex:
			owed++
		case "load":
		default:
			t.Fatalf("the owned load recorded unrelated whole work: %+v", whole)
		}
	}
	if owed != 1 {
		t.Fatalf("committed initialization recorded %d owed-index paths, want one: %+v", owed, work.Whole)
	}
	second, err := layoutRenderingForSchema(current, tree)
	if err != nil {
		t.Fatal(err)
	}
	service.startBlockWork()
	before := pmdoc.ParseWork()
	whole, blocks, parses := pmdoc.RenderActivityForTest(func() {
		second, err = service.roomTotalsOf(t.Context(), service.store.Pool, artifactID, nil, tree, second)
	})
	if err != nil || whole != 0 || blocks != 0 || parses != 0 || pmdoc.ParseWork() != before {
		t.Fatalf("matched context repeated measurement: whole=%d blocks=%d parses=%d; error=%v", whole, blocks, parses, err)
	}
	if got, held := second.currentLayout().DocumentTotals(); !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("second-load totals=%+v (%t), want %+v", got, held, want)
	}
	if work, _ := readBlockWork(t, service); !reflect.DeepEqual(work, blockWork{}) {
		t.Fatalf("matched context recorded block work: %+v", work)
	}
}

type totalsContextQueryer struct {
	totalsQueryer
	afterScan func()
	cutReads  int
}

func (q *totalsContextQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.cutReads++
	return q.totalsQueryer.Query(ctx, sql, args...)
}

func (q *totalsContextQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	hook := q.afterScan
	q.afterScan = nil
	return totalsContextScanRow{Row: q.totalsQueryer.QueryRow(ctx, sql, args...), afterScan: hook}
}

type totalsContextScanRow struct {
	pgx.Row
	afterScan func()
}

func (row totalsContextScanRow) Scan(dest ...any) error {
	if err := row.Row.Scan(dest...); err != nil {
		return err
	}
	if row.afterScan != nil {
		row.afterScan()
	}
	return nil
}

//nolint:paralleltest // It publishes the process-wide context inside a real totals-row scan.
func TestPersistedTotalsLatestDeltaPublicationDuringScan(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#held}\nAlready here.\n:::\n\nTarget paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	loaded, err := service.loadStoredDocument(t.Context(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, loaded.Doc, func(tree *pmdoc.Node) {
		tree.Children[1].Children[0].Text = "Changed browser paragraph."
	})
	old := pmdoc.CurrentSchemaContext()
	tree, err := treeOfSchema(loaded.Doc, old)
	if err != nil {
		t.Fatal(err)
	}
	control, err := layoutRenderingForSchema(old, tree)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readLoadTotals(t.Context(), service.store.Pool, artifactID, control.markdown, old)
	if err != nil || !read.held || read.own != nil || read.latest.totals == nil || read.latest.state == nil {
		t.Fatalf("the overlap fixture has no stored latest-state delta: %+v; error=%v", read, err)
	}
	if read.latest.state.rendererVersion != pmdoc.RendererVersion || !read.latest.schema.EqualEffective(old) {
		t.Fatal("the overlap fixture has another renderer or totals context")
	}
	change, ok := changeSinceVersion(loaded.Doc, read.latest.state)
	if !ok || change.versionBlocks != change.blocks.Blocks() || change.loadBlocks != len(tree.Children) || len(change.removed) == 0 {
		t.Fatalf("the overlap fixture has no usable version cuts: ok=%t change=%+v", ok, change)
	}
	_, wantOld := totalsContextReference(t, old, tree)
	controlQueryer := &totalsContextQueryer{totalsQueryer: service.store.Pool}
	control, err = service.roomTotalsOf(t.Context(), controlQueryer, artifactID, loaded.Doc, tree, control)
	if err != nil {
		t.Fatal(err)
	}
	if got, held := control.currentLayout().DocumentTotals(); !held || !reflect.DeepEqual(got, wantOld) || control.totalsCause != "" || controlQueryer.cutReads != 1 {
		t.Fatalf("the matching-context delta was not usable: totals=%+v (%t), want %+v; cause=%q cuts=%d",
			got, held, wantOld, control.totalsCause, controlQueryer.cutReads)
	}

	blocker := pmdoc.BeginSchemaUse()
	defer blocker.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	changed := totalsTaskSchema(t, true)
	go func() { installed <- pmdoc.InstallContext(ctx, changed) }()
	testwait.UntilBeforeAnswer(t, "announced SQL-overlap context", "schema publication", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced
	})
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	rendering, err := layoutRenderingForSchema(production.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := production.PrepareRendering(t.Context(), rendering.schema, schemaTreeReader(tree)); err != nil {
		t.Fatal(err)
	}
	cell := rendering.schema
	published := false
	queryer := &totalsContextQueryer{totalsQueryer: service.store.Pool}
	queryer.afterScan = func() {
		if !cell.Facts().Context.EqualEffective(old) {
			t.Fatal("the SQL scan did not begin under the old context")
		}
		blocker.Close()
		if err := testwait.Receive(t, "publication before the totals-row scan returns", installed); err != nil {
			t.Fatal(err)
		}
		if cell.Facts().Context.EqualEffective(old) || !cell.Facts().Context.EqualEffective(pmdoc.CurrentSchemaContext()) {
			t.Fatal("publication did not replace the exact prepared rendering cell")
		}
		published = true
	}
	service.startBlockWork()
	whole, blocks, parses := pmdoc.RenderActivityForTest(func() {
		rendering, err = service.roomTotalsOf(t.Context(), queryer, artifactID, loaded.Doc, tree, rendering)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !published || queryer.afterScan != nil {
		t.Fatal("the one-shot SQL scan/publication hook was not consumed")
	}
	current := pmdoc.CurrentSchemaContext()
	_, want := totalsContextReference(t, current, tree)
	if old.Version() != current.Version() || old.EqualEffective(current) || wantOld.Uncreatable != 0 || want.Uncreatable != 1 {
		t.Fatal("the overlap fixture did not change its totals at the same schema version")
	}
	facts := rendering.schema.Facts()
	got, held := rendering.currentLayout().DocumentTotals()
	if facts.Layout == nil || !facts.Context.EqualEffective(current) || !facts.Layout.SchemaContext().EqualEffective(facts.Context) || held && !reflect.DeepEqual(got, want) {
		t.Errorf("mismatched totals delta attached foreign-context layout: totals=%+v (%t), want %+v; facts=%x layout=%x current=%x",
			got, held, want, facts.Context.Identity(), facts.Layout.SchemaContext().Identity(), current.Identity())
	}
	if queryer.cutReads != 0 {
		t.Errorf("mismatched totals delta read version cuts: got %d queries, want none", queryer.cutReads)
	}
	if whole != 0 || blocks != 0 || parses != 0 {
		t.Errorf("mismatched totals delta measured blocks: whole=%d blocks=%d parses=%d, want no render or whole parse", whole, blocks, parses)
	}
	if rendering.totalsCause != "" {
		t.Fatalf("the context mismatch introduced a whole fallback: %q", rendering.totalsCause)
	}
	if work, _ := readBlockWork(t, service); len(work.Whole) > 1 || len(work.Whole) == 1 && (work.Whole[0].Site != indexWholeSite || work.Whole[0].Cause != wholeCauseOwedIndex) {
		t.Fatalf("the context mismatch recorded a whole fallback instead of optional current-context initialization: %+v", work.Whole)
	}
}

//nolint:paralleltest // It changes the effective context while retaining an old-context consumer.
func TestPersistedTotalsContextSpecificLayoutRefusesForeignConsumer(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	tree, err := pmdoc.Parse("Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	old := pmdoc.CurrentSchemaContext()
	_, foreign := totalsContextReference(t, old, tree)
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.CurrentSchemaContext()
	rendering, err := layoutRenderingForSchema(current, tree)
	if err != nil {
		t.Fatal(err)
	}
	_, want := totalsContextReference(t, current, tree)
	if old.Version() != current.Version() || old.EqualEffective(current) || foreign.Uncreatable != 0 || want.Uncreatable != 1 {
		t.Fatal("the consumer fixture lacks distinct same-version totals")
	}
	before := rendering.schema.Facts()
	if _, held := before.Layout.DocumentTotals(); held {
		t.Fatal("the consumer fixture already holds totals")
	}
	calls := 0
	rejected := rendering.schema.WithLayoutForContext(old, func(layout *pmdoc.Layout) *pmdoc.Layout {
		calls++
		return layout.WithDocumentTotals(foreign)
	})
	if calls != 0 {
		t.Fatalf("context-specific layout change invoked for another context: got %d calls, want none", calls)
	}
	after := rejected.Facts()
	if _, held := after.Layout.DocumentTotals(); held || after.Layout != before.Layout || !after.Context.EqualEffective(current) || !after.Layout.SchemaContext().EqualEffective(after.Context) {
		t.Fatal("a foreign-context consumer changed the layout, context or totals")
	}
	accepted := rejected.WithLayoutForContext(current, func(layout *pmdoc.Layout) *pmdoc.Layout {
		calls++
		return layout.WithDocumentTotals(want)
	})
	if got, held := accepted.Facts().Layout.DocumentTotals(); calls != 1 || !held || !reflect.DeepEqual(got, want) || !accepted.Facts().Context.EqualEffective(current) {
		t.Fatalf("matching-context layout change did not attach exact totals: calls=%d totals=%+v (%t), want %+v", calls, got, held, want)
	}
	if _, held := rendering.currentLayout().DocumentTotals(); held {
		t.Fatal("the matching consumer changed the source cell's totals")
	}
}

//nolint:paralleltest // It initializes room-first totals after a same-integer context change.
func TestPersistedTotalsRoomLoadStoresContextOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, artifactID, tree := totalsContextSeed(t, "Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	old := pmdoc.CurrentSchemaContext()
	oldMarkdown, wantOld := totalsContextReference(t, old, tree)
	if got, held, err := readStoredTotals(t.Context(), service.store.Pool, artifactID, oldMarkdown, old); err != nil || !held || !reflect.DeepEqual(got, wantOld) {
		t.Fatalf("the room fixture has no exact stored old-context totals: %+v (%t); error=%v", got, held, err)
	}
	if err := pmdoc.InstallContext(t.Context(), totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.CurrentSchemaContext()
	markdown, want := totalsContextReference(t, current, tree)
	if old.Version() != current.Version() || old.EqualEffective(current) || wantOld.Uncreatable != 0 || want.Uncreatable != 1 {
		t.Fatal("the room fixture did not change its totals at the same schema version")
	}
	read, err := readLoadTotals(t.Context(), service.store.Pool, artifactID, markdown, current)
	if err != nil || !read.indexed || read.own != nil || read.latest.totals != nil || !read.ownMismatch {
		t.Fatalf("the room fixture is not an indexed mismatch without current totals: %+v; error=%v", read, err)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the first socket would reuse an already-loaded room")
	}
	type preloadObservation struct {
		doc   *crdt.Doc
		facts pmdoc.SchemaRenderingFacts
	}
	preloads := make(chan preloadObservation, 2)
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room != artifactID {
			return
		}
		value, held := service.preloads.Load(room)
		if !held {
			return
		}
		preload := value.(*preloadedDocument)
		preload.mu.Lock()
		observation := preloadObservation{doc: preload.doc}
		if preload.rendered.rendering != nil {
			observation.facts = preload.rendered.rendering.schema.Facts()
		}
		preload.mu.Unlock()
		preloads <- observation
	}
	type roomLoadObservation struct {
		doc                   *crdt.Doc
		whole, blocks, parses int
		err                   error
	}
	loads := make(chan roomLoadObservation, 2)
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room != artifactID {
			return load(ctx, room, doc)
		}
		var observation roomLoadObservation
		observation.doc = doc
		observation.whole, observation.blocks, observation.parses = pmdoc.RenderActivityForTest(func() {
			observation.err = load(ctx, room, doc)
		})
		loads <- observation
		return observation.err
	}
	server := newTestServer(t, service)
	for attempt := range 2 {
		service.startBlockWork()
		connection := admitSocket(t, server.URL, artifactID, "the socket loading indexed context totals")
		preloaded := testwait.Receive(t, "the socket admission's source-owning preload", preloads)
		observed := testwait.Receive(t, "the actual room load through onLoadDocument", loads)
		if observed.err != nil || service.srv.GetDoc(artifactID) != observed.doc || preloaded.doc != observed.doc {
			t.Fatalf("socket load %d did not publish the observed resident document: %v", attempt+1, observed.err)
		}
		if preloaded.facts.Layout == nil || !preloaded.facts.Context.EqualEffective(current) {
			t.Fatal("the room did not receive a current-context preload rendering")
		}
		if _, held := preloaded.facts.Layout.DocumentTotals(); held {
			t.Fatal("socket admission initialized totals before the room-queryer boundary")
		}
		var facts pmdoc.SchemaRenderingFacts
		observed.doc.View(func(*crdt.ApplyView) {
			room := service.renderingOf(observed.doc)
			if room != nil && room.rendering != nil {
				facts = room.rendering.schema.Facts()
			}
		})
		if facts.Layout == nil {
			t.Fatal("the socket's resident room retained no rendering")
		}
		if got, held := facts.Layout.DocumentTotals(); !held || !reflect.DeepEqual(got, want) || !facts.Context.EqualEffective(current) || !facts.Layout.SchemaContext().EqualEffective(current) {
			t.Fatalf("room-load totals=%+v (%t), want exact current-context %+v", got, held, want)
		}
		if _, kept := service.preloads.Load(artifactID); kept {
			t.Fatal("the socket's preload was not handed to the room")
		}
		if got, held, err := readStoredTotals(t.Context(), service.store.Pool, artifactID, markdown, current); err != nil || !held || !reflect.DeepEqual(got, want) {
			t.Fatalf("room-first committed context totals=%+v (%t), want %+v; error=%v", got, held, want, err)
		}
		work, recorded := readBlockWork(t, service)
		if !recorded {
			t.Fatal("the service recorded no room-load work")
		}
		owed := 0
		for _, whole := range work.Whole {
			if whole.Cause == wholeCauseOwedIndex {
				owed++
			}
		}
		wantOwed := 1 - attempt
		if owed != wantOwed {
			t.Fatalf("room-first initialization recorded %d owed-index paths on load %d, want %d: %+v", owed, attempt+1, wantOwed, work.Whole)
		}
		if attempt == 1 && (observed.whole != 0 || observed.blocks != 0 || observed.parses != 0) {
			t.Fatalf("committed room reload repeated measurement: whole=%d blocks=%d parses=%d", observed.whole, observed.blocks, observed.parses)
		}
		leaveDocument(connection)
		closeDocumentRoom(t, service, artifactID)
	}
}
