package docs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The real stamp constructor follows the grammar of the same tree the renderer writes, not a
// count of math elements. In particular, an empty inline formula selects no math grammar, while
// an empty display formula does. Each real stored rebuild reads that stamp, not its build's
// creation policy.
func TestMathRenderStampAndRebuildUseTheWriterGrammarAcrossBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	text := func(value string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: value} }
	paragraph := func(children ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: children}
	}
	document := func(children ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: "doc", Children: children}
	}
	inline := document(paragraph(text("Pay "), &pmdoc.Node{Type: "math_inline", Children: []*pmdoc.Node{text("x")}}, text(" and $b$ now.")))
	display := document(&pmdoc.Node{Type: "math_block", Children: []*pmdoc.Node{text(`\sum_{i=1}^{n} a_i`)}}, paragraph(text("Pay $b$ now.")))
	emptyDisplay := document(&pmdoc.Node{Type: "math_block"})
	empty := document(paragraph())
	rows := []struct {
		name              string
		tree, want        *pmdoc.Node
		math              bool
		base, mathWritten string
	}{
		{"existing inline math beside text dollars", inline, inline, true, "", "Pay $x$ and \\$b\\$ now.\n"},
		{"existing display math beside text dollars", display, display, true, "", "$$\n\\sum_{i=1}^{n} a_i\n$$\n\nPay \\$b\\$ now.\n"},
		{"empty display math", emptyDisplay, emptyDisplay, true, "", "$$\n$$\n"},
		{"text dollars", document(paragraph(text("Pay $b$ now."))), document(paragraph(text("Pay $b$ now."))), false, "Pay $b$ now.\n", "Pay \\$b\\$ now.\n"},
		{"empty inline beside prices", document(paragraph(&pmdoc.Node{Type: "math_inline"}, text("$5 and $6"))), document(paragraph(text("$5 and $6"))), false, "$5 and $6\n", "\\$5 and \\$6\n"},
		{"empty inline beside paired dollars", document(paragraph(&pmdoc.Node{Type: "math_inline"}, text("Pay $b$ now."))), document(paragraph(text("Pay $b$ now."))), false, "Pay $b$ now.\n", "Pay \\$b\\$ now.\n"},
		{"empty document", empty, empty, false, "", ""},
	}
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("written on the "+writer.name+", rebuilt on the "+reader.name, func(t *testing.T) {
				for _, row := range rows {
					t.Run(row.name, func(t *testing.T) {
						var markdown string
						var stamp RenderStamp
						func() {
							if writer.creating {
								defer pmdoc.CreateStagedForTest()()
							}
							var err error
							markdown, err = pmdoc.Render(row.tree)
							if err != nil {
								t.Fatal(err)
							}
							stamp = renderStampOf(slog.Default(), "math-stamp", row.tree)
						}()
						wantStamp, wantMarkdown := pmdoc.RendererVersion, row.base
						if writer.creating || row.math {
							wantStamp, wantMarkdown = max(pmdoc.RendererVersion, pmdoc.MathRendererVersion), row.mathWritten
						}
						if stamp.Renderer == nil || stamp.Token == nil {
							t.Fatalf("rendered %q received an incomplete stamp: %+v", markdown, stamp)
						}
						if *stamp.Renderer != wantStamp || markdown != wantMarkdown {
							t.Fatalf("rendered %q at renderer %d, want %q at renderer %d", markdown, *stamp.Renderer, wantMarkdown, wantStamp)
						}
						database := storetest.Open(t)
						artifactID := createDocument(t, database, "Placeholder.\n")
						if _, err := database.Pool.Exec(context.Background(), `
							update artifact_versions set markdown = $2, renderer_version = $3, document_token = $4
							where artifact_id = $1
						`, artifactID, markdown, stamp.Renderer, stamp.Token); err != nil {
							t.Fatal(err)
						}
						persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
						service := New(Deps{Store: database, Persistence: persist})
						testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
						onMathBuild(t, reader.creating)
						if _, version, err := rebuildDocument(t, service, artifactID, nil); err != nil || version.Wrote {
							t.Fatalf("rebuild the actual stored stamp: wrote=%t, error=%v", version.Wrote, err)
						}
						back := persistedProofTree(t, database, artifactID)
						if !back.Equal(row.want) {
							got, _ := back.JSON()
							want, _ := row.want.JSON()
							t.Fatalf("rebuild of %q at renderer %d gave %s, want %s", markdown, *stamp.Renderer, got, want)
						}
					})
				}
			})
		}
	}
}

// A read-only writer re-saving existing math takes the same real version-writing path as a
// creating writer. The stamp persisted by SnapshotVersion must keep both formulas on a rebuild
// on either reader, including literal dollars beside them.
func TestMathVersionSaveAndRebuildKeepExistingFormulasAcrossBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const markdown = "Before $x$ and \\$b\\$ now.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n"
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("saved on the "+writer.name+", rebuilt on the "+reader.name, func(t *testing.T) {
				database := storetest.Open(t)
				artifactID := createDocument(t, database, "Placeholder.\n")
				persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database)}
				deps := testServiceDeps(database)
				deps.Persistence, deps.Settle = persist, time.Hour
				service := New(deps)
				testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
				seedServiceText(t, service, artifactID, "Placeholder.\n")
				tree := parseHoldingMath(t, markdown)
				func() {
					defer pmdoc.CreateStagedForTest()()
					editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
				}()
				var saved VersionResult
				func() {
					if writer.creating {
						defer pmdoc.CreateStagedForTest()()
					}
					if err := joinedWrite(service, func(ctx context.Context) (err error) {
						saved, err = service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
						return err
					}); err != nil || !saved.Wrote {
						t.Fatalf("save the existing formulas: wrote=%t, error=%v", saved.Wrote, err)
					}
				}()
				var stored string
				var renderer int
				if err := database.Pool.QueryRow(context.Background(), `
					select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2
				`, artifactID, saved.Version.Number).Scan(&stored, &renderer); err != nil {
					t.Fatal(err)
				}
				if stored != markdown || renderer != max(pmdoc.RendererVersion, pmdoc.MathRendererVersion) {
					t.Fatalf("the actual saved version holds %q stamped %d, want %q at the math renderer", stored, renderer, markdown)
				}
				awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
				awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
				evictRoomLoadRoom(t, service, artifactID)
				persist.invalid = true
				onMathBuild(t, reader.creating)
				if report, rebuilt, err := rebuildDocument(t, service, artifactID, nil); err != nil || rebuilt.Wrote || report.SourceVersion != saved.Version.Number {
					t.Fatalf("rebuild saved version %d: report=%+v, wrote=%t, error=%v", saved.Version.Number, report, rebuilt.Wrote, err)
				}
				if back := persistedProofTree(t, database, artifactID); !back.Equal(tree) {
					got, _ := back.JSON()
					want, _ := tree.JSON()
					t.Fatalf("the saved version rebuilt as %s, want %s", got, want)
				}
			})
		}
	}
}

// A save that replaces the last formula with literal dollars changes the document even where
// reading its previous math-grammar rendering as base Markdown would erase that difference.
// The formula-only row also has identical bytes before and after on the read-only writer.
func TestMathVersionComparisonStoresAFormulaReplacedWithLiteralDollarsAcrossBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, row := range []struct{ name, written, text string }{
		{"beside literal dollars", "Literal \\$x\\$ beside $y$.\n", "Literal $x$ beside $y$."},
		{"identical bytes in different grammars", "$y$\n", "$y$"},
	} {
		for _, writer := range mathBuilds {
			for _, reader := range mathBuilds {
				t.Run(row.name+"/saved on the "+writer.name+", changed on the "+reader.name, func(t *testing.T) {
					database := storetest.Open(t)
					artifactID := createDocument(t, database, "Placeholder.\n")
					persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database)}
					deps := testServiceDeps(database)
					deps.Persistence, deps.Settle = persist, time.Hour
					service := New(deps)
					testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
					seedServiceText(t, service, artifactID, "Placeholder.\n")
					tree := parseHoldingMath(t, row.written)
					func() {
						defer pmdoc.CreateStagedForTest()()
						editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
					}()
					func() {
						if writer.creating {
							defer pmdoc.CreateStagedForTest()()
						}
						snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
					}()
					var before, renderer int
					var stored string
					if err := database.Pool.QueryRow(context.Background(), `
						select number, markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
					`, artifactID).Scan(&before, &stored, &renderer); err != nil {
						t.Fatal(err)
					}
					if renderer != max(pmdoc.RendererVersion, pmdoc.MathRendererVersion) || stored != row.written {
						t.Fatalf("the actual first save holds %q at renderer %d, want %q at the math-grammar stamp", stored, renderer, row.written)
					}
					onMathBuild(t, reader.creating)
					after := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
						Type: "paragraph", Attrs: tree.Children[0].Attrs,
						Children: []*pmdoc.Node{{Type: "text", Text: row.text}},
					}}}
					editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return after })
					var saved VersionResult
					if err := joinedWrite(service, func(ctx context.Context) (err error) {
						saved, err = service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
						return err
					}); err != nil || !saved.Wrote || saved.Version.Number != before+1 {
						t.Fatalf("replacing formula y with literal $y$ saved version %d (wrote=%t, error=%v), want new version %d", saved.Version.Number, saved.Wrote, err, before+1)
					}
					awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
					awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
					evictRoomLoadRoom(t, service, artifactID)
					persist.invalid = true
					if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
						t.Fatal(err)
					}
					if back := persistedProofTree(t, database, artifactID); !back.Equal(after) {
						got, _ := back.JSON()
						t.Fatalf("rebuilding the saved literal dollars resurrected a formula: %s", got)
					}
				})
			}
		}
	}
}

func TestMathVersionComparisonKeepsStampFourDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, reader := range mathBuilds {
		t.Run(reader.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Literal $x$.\n")
			snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
			if _, err := service.store.Pool.Exec(context.Background(), `
				update artifact_versions set renderer_version = 4 where artifact_id = $1
			`, artifactID); err != nil {
				t.Fatal(err)
			}
			awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
			awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
			evictRoomLoadRoom(t, service, artifactID)
			onMathBuild(t, reader.creating)
			var saved VersionResult
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				saved, err = service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
				return err
			}); err != nil || saved.Wrote {
				t.Fatalf("an unchanged stamp-4 text version was read as a formula: wrote=%t, error=%v", saved.Wrote, err)
			}
		})
	}
}
