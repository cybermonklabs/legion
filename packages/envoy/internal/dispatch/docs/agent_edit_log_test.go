package docs

// The log line of one agent edit, whose rows name the head's recordVersionTotals,
// wholeCauseNoVersionState and createdEditCostDocument. job.sh lists this file in copySkipped, so
// the base tree compiles without it; the docs-head-only command runs its test at the head.

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Each committed agent edit logs one Info line with its room, residency, path, whole-work counts,
// state reads and causes, but no document text. Refused edits log none. This test requires
// those log fields and the recorder's counts.
func TestAnAgentEditLogsItsPath(t *testing.T) {
	t.Parallel()
	// Every paragraph of the fixtures carries this marker, which no field of the line may hold.
	const marker = "MARKEDTEXT"
	const document = "Alpha paragraph holds " + marker + " the words the edit rewrites.\n\nBravo paragraph holds " + marker + " words of its own.\n"
	const html = "Opening <span>~~~</span> paragraph holds " + marker + ".\n\n" + document
	leakingHTML := &pmdoc.Node{
		Type: "doc",
		Children: []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "Opening "},
				{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<!--")}}},
				{Type: "text", Text: " paragraph holds " + marker + "."},
			}},
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Alpha paragraph holds " + marker + " the words the edit rewrites."}}},
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bravo paragraph holds " + marker + " words of its own."}}},
		},
	}
	editAlpha := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
	for _, row := range []struct {
		name     string
		document string
		tree     *pmdoc.Node
		// written says version 1 is the raw-SQL fixture's (createDocument), as a build before the
		// version states wrote it: no row records its state. Every other row's version 1 is the one
		// document creation writes (createdEditCostDocument).
		written bool
		// prepare leaves the room as the row needs it and answers nothing; the edit follows.
		prepare func(t *testing.T, service *Service, artifactID string)
		ops     []model.EditOp
		refused bool
		want    map[string]string
		causes  string
	}{
		{
			name:     "a warm edit",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				// The document's latest version is this renderer version's: this row is the plain
				// warm edit, which pays no re-read of that version.
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
			},
			ops:  editAlpha,
			want: map[string]string{"path": "warm", "room_resident": "true"},
		},
		{
			name:     "a warm edit ahead of a version that records no state",
			document: document,
			written:  true,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				// Version 1 is the raw-SQL fixture's, which records no state, and the stored
				// document holds the row's seed past it. Its totals are stored, as the index pass
				// of a later build stores them, so the room's load is ahead of a version whose
				// totals stand, and what it lacks is that version's state.
				ctx := context.Background()
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
				markdown := versionMarkdown(t, service.store, artifactID, 1)
				tree, err := pmdoc.ParseRendering(markdown)
				if err != nil {
					t.Fatalf("parse version 1: %v", err)
				}
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the totals write: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := recordVersionTotals(withSchemaContext(ctx, pmdoc.CurrentSchemaContext()), tx, artifactID, 1, markdown, pmdoc.WholeDocument(tree), nil); err != nil {
					t.Fatalf("store version 1's totals: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit version 1's totals: %v", err)
				}
				if err := service.warmLiveDocument(ctx, artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "warm", "whole_renders": "1"},
			causes: wholeCauseNoVersionState,
		},
		{
			name:     "a cold edit",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				// The latest version is this renderer version's, as the plain rows' is: the
				// row's whole work is its load's and not a re-read's.
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
				closeDocumentRoom(t, service, artifactID)
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "cold", "room_resident": "false", "whole_renders": "1"},
			causes: "load",
		},
		{
			name:     "a warm edit of a document holding a mid-line inline html node",
			document: html,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
			},
			ops:  editAlpha,
			want: map[string]string{"path": "warm", "whole_renders": "0"},
		},
		{
			name: "a warm edit of a document holding a leaking inline html node",
			tree: leakingHTML,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "warm", "whole_renders": "1"},
			causes: "verbatim text",
		},
		{
			name:     "a warm edit whose latest version another renderer stored",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_versions set renderer_version = $2 where artifact_id = $1
				`, artifactID, pmdoc.RendererVersion-1); err != nil {
					t.Fatalf("stamp the latest version with another renderer: %v", err)
				}
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "warm"},
			causes: "other renderer",
		},
		{
			name:     "a warm edit whose latest version no renderer stamped",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				// Document creation stamps its version with this renderer version: the row's
				// version is one no renderer stamped, as an older build's create left it.
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_versions set renderer_version = null where artifact_id = $1
				`, artifactID); err != nil {
					t.Fatalf("clear the latest version's renderer stamp: %v", err)
				}
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "warm", "whole_renders": "1"},
			causes: "other renderer",
		},
		{
			name:     "a warm edit of a document whose block index is owed while its room holds its totals",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				ctx := context.Background()
				if err := service.warmLiveDocument(ctx, artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
				if err := oweDocumentIndex(ctx, service.store.Pool, artifactID, refs.BlockIndexMarkingRule); err != nil {
					t.Fatalf("leave the document's block index owed: %v", err)
				}
			},
			ops:    editAlpha,
			want:   map[string]string{"path": "warm", "whole_renders": "1"},
			causes: wholeCauseOwedIndex,
		},
		{
			name:     "a refused edit",
			document: document,
			prepare: func(t *testing.T, service *Service, artifactID string) {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("load the document's room: %v", err)
				}
			},
			ops:     []model.EditOp{{Op: "replace", Find: "A phrase the document does not hold", With: "x"}},
			refused: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			var service *Service
			var artifactID string
			if row.written {
				service, artifactID = newTestServiceTo(t, logger)
				service.settle = stagedAhead
				// Match document creation: version 1 already has an index. Otherwise this edit
				// also renders that raw-SQL fixture version to date its unindexed text.
				if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
					t.Fatalf("index the fixture's first version: %+v", tick)
				}
			} else {
				service, artifactID = createdEditCostDocument(t, logger)
			}
			if row.tree != nil {
				pmdoc.EnsureBlockIDs(row.tree)
				update, err := encodeDocumentTree(row.tree)
				if err != nil {
					t.Fatalf("encode the row's document: %v", err)
				}
				if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, update); err != nil {
					t.Fatalf("store the row's document: %v", err)
				}
			} else {
				seedServiceText(t, service, artifactID, row.document)
			}
			row.prepare(t, service, artifactID)
			mark := logs.Len()

			base := readForkReads(service)
			_, err := editCostApply(service, artifactID, row.ops, nil)
			if row.refused {
				if err == nil {
					t.Fatal("the row's edit was taken, want it refused")
				}
				if fields, logged := editCostAgentEditLine(t, logs, mark); logged {
					t.Fatalf("the refused edit logged %v, want no `dispatch: agent edit` line", fields)
				}
				return
			}
			if err != nil {
				t.Fatalf("the edit answered %v, want it taken", err)
			}
			reads := readForkReads(service).minus(base)
			fields, logged := editCostAgentEditLine(t, logs, mark)
			if !logged {
				t.Fatalf("the edit logged no `dispatch: agent edit` line: the line is the head's (head only). The log held:\n%s", logs.String()[mark:])
			}
			t.Logf("the edit logged %v", fields)
			if fields["room"] != artifactID {
				t.Errorf("the line names room %q, want %q", fields["room"], artifactID)
			}
			for name, want := range row.want {
				if fields[name] != want {
					t.Errorf("the line holds %s=%q, want %q", name, fields[name], want)
				}
			}
			if fields["whole_causes"] != row.causes {
				t.Errorf("the line holds whole_causes=%q, want %q", fields["whole_causes"], row.causes)
			}
			if got := fields["stored_state_cause"]; got != "" {
				t.Errorf("the one-operation edit logged stored_state_cause=%q, want no stored-state path", got)
			}
			if got := fields["fork_reads"]; got != strconv.FormatUint(reads.read, 10) {
				t.Errorf("the line holds fork_reads=%q, want %d, the reads forkTrees counted for the edit", got, reads.read)
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatalf("this tree's *Service holds no BlockWorkForTest method, which the line's counts are compared with: the recorder is the head's (head only)")
			}
			t.Logf("the edit's whole work: %+v", work.Whole)
			if got := fields["whole_renders"]; got != strconv.Itoa(len(work.Whole)) {
				t.Errorf("the line holds whole_renders=%q, want %d, what the recorder counted", got, len(work.Whole))
			}
			for name, value := range fields {
				if strings.Contains(value, marker) {
					t.Errorf("the line holds %s=%q, which carries the document's own text", name, value)
				}
			}
		})
	}
	t.Run("a later operation after a disjoint browser commit", func(t *testing.T) {
		t.Parallel()
		logs, logger := testLogger(slog.LevelInfo)
		service, artifactID := newTestServiceTo(t, logger)
		service.settle = stagedAhead
		if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
			t.Fatalf("index the fixture's first version: %+v", tick)
		}
		seedServiceText(t, service, artifactID, readPointProse)
		readPointLoadRoom(t, service, artifactID)
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
		mark := logs.Len()
		if err := joinedWrite(service, func(ctx context.Context) error {
			if err := readPointApply(ctx, service, artifactID, readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
				return err
			}
			editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph still holds"))
			if err := readPointApply(ctx, service, artifactID, readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
			return err
		}); err != nil {
			t.Fatalf("write two operations beside the browser: %v", err)
		}
		fields, logged := editCostAgentEditLine(t, logs, mark)
		if !logged || fields["stored_state_cause"] != "changed fragment" {
			t.Fatalf("the edit logged %v, want stored_state_cause=%q", fields, "changed fragment")
		}
	})
}
