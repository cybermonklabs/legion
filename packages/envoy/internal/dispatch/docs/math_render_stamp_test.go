package docs

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
				service, artifactID, database, persist, tree := seedRebuildableMath(t, markdown)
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
				leaveTheWritersBuild(t, service, artifactID)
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
					service, artifactID, database, persist, tree := seedRebuildableMath(t, row.written)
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
					leaveTheWritersBuild(t, service, artifactID)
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

func TestMathVersionComparisonKeepsBaseStampDollarsAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, reader := range mathBuilds {
		t.Run(reader.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Literal $x$.\n")
			snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
			if _, err := service.store.Pool.Exec(context.Background(), `
				update artifact_versions set renderer_version = $2 where artifact_id = $1
			`, artifactID, pmdoc.RendererVersion); err != nil {
				t.Fatal(err)
			}
			leaveTheWritersBuild(t, service, artifactID)
			onMathBuild(t, reader.creating)
			var saved VersionResult
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				saved, err = service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
				return err
			}); err != nil || saved.Wrote {
				t.Fatalf("an unchanged base-stamped text version was read as a formula: wrote=%t, error=%v", saved.Wrote, err)
			}
		})
	}
}

// writtenOn is tree's rendering and the render stamp a version write of tree stores, as a build
// that creates math (creating) or one that may only read math writes them: the real renderer and
// the real stamp constructor (renderStampOf).
func writtenOn(t *testing.T, creating bool, tree *pmdoc.Node) (string, RenderStamp) {
	t.Helper()
	if creating {
		defer pmdoc.CreateStagedForTest()()
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	stamp := renderStampOf(slog.Default(), "math-comparison", tree)
	if stamp.Renderer == nil {
		t.Fatalf("rendered %q received no renderer stamp", markdown)
	}
	return markdown, stamp
}

// textDocument is a document of one paragraph holding value as text, dollars and all.
func textDocument(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: value}}}}}
}

// inlineFormula is the paragraph content `Pay `, the inline formula y and ` now.`, which the math
// grammar writes `Pay $y$ now.`: the same bytes the base grammar writes for the text alone.
func inlineFormula() []*pmdoc.Node {
	return []*pmdoc.Node{
		{Type: "text", Text: "Pay "},
		{Type: "math_inline", Children: []*pmdoc.Node{{Type: "text", Text: "y"}}},
		{Type: "text", Text: " now."},
	}
}

// leaveTheWritersBuild stores and evicts the writer's room, so the next build's reads and renders
// of the document are its own rather than the writer build's resident rendering.
func leaveTheWritersBuild(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
	evictRoomLoadRoom(t, service, artifactID)
}

// seedRebuildableMath is a test service whose document holds markdown's tree, math included, as
// seedHoldingMath seeds one, on a database of its own and a persistence a row can turn invalid
// (persist.invalid), so that a rebuild reads the document from its stored versions alone
// (rebuildCaptureStore). Settlement waits an hour, so only the row's own saves and settlements
// version the document. tree is the tree the document holds.
func seedRebuildableMath(t *testing.T, markdown string) (service *Service, artifactID string, database *store.Store, persist *rebuildCaptureStore, tree *pmdoc.Node) {
	t.Helper()
	database = storetest.Open(t)
	artifactID = createDocument(t, database, "Placeholder.\n")
	persist = &rebuildCaptureStore{VersionedStore: NewPgVersioned(database)}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = persist, time.Hour
	service = New(deps)
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	seedServiceText(t, service, artifactID, "Placeholder.\n")
	tree = parseHoldingMath(t, markdown)
	defer pmdoc.CreateStagedForTest()()
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
	return service, artifactID, database, persist, tree
}

// approvedAtVersion reports whether version number of artifactID stands approved.
func approvedAtVersion(t *testing.T, service *Service, artifactID string, number int) bool {
	t.Helper()
	var approved bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select exists (select 1 from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved')
	`, artifactID, number).Scan(&approved); err != nil {
		t.Fatal(err)
	}
	return approved
}

// saveOnMathBuild versions artifactID's live text in actor's name (snapshotAndCommitVersion), on
// the build that creates math where creating is set and on the build the row runs on otherwise,
// and answers the version it wrote.
func saveOnMathBuild(t *testing.T, creating bool, service *Service, artifactID string, actor model.Actor) int {
	t.Helper()
	if creating {
		defer pmdoc.CreateStagedForTest()()
	}
	before := latestVersionNumber(t, service, artifactID)
	snapshotAndCommitVersion(t, service, artifactID, actor)
	saved := latestVersionNumber(t, service, artifactID)
	if saved != before+1 {
		t.Fatalf("the save wrote no new version after version %d", before)
	}
	return saved
}

// An approval carries to a version that restores the approved text, each version read in the
// grammar its own stamp names. Formula y replaced with the same bytes as text carries nothing on
// any pair of builds, though the read-only writer stores byte-identical markdown. Literal dollars
// respelled for the grammar of the build that saves restore the approved text on every pair, so
// the approval carries back to it after an edit and its undo.
func TestMathApprovalCarryReadsEachVersionInItsGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	alice := model.Actor{Kind: "user", ID: "alice"}
	setText := func(value string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: value}}
			return tree
		}
	}
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("approved on the "+writer.name+", saved on the "+reader.name, func(t *testing.T) {
				t.Run("formula y replaced with the same bytes as text", func(t *testing.T) {
					service, artifactID := seedHoldingMath(t, "Pay $y$ now.\n")
					approved := saveOnMathBuild(t, writer.creating, service, artifactID, alice)
					approveStoredVersion(t, service.store, artifactID, approved, "alice")
					leaveTheWritersBuild(t, service, artifactID)
					onMathBuild(t, reader.creating)
					editLiveTree(t, service, artifactID, setText("Pay $y$ now."))
					replaced := saveOnMathBuild(t, false, service, artifactID, alice)
					if !reader.creating && versionMarkdown(t, service.store, artifactID, replaced) != versionMarkdown(t, service.store, artifactID, approved) {
						t.Fatalf("the read-only build stored %q for the text, want the approved formula's bytes %q", versionMarkdown(t, service.store, artifactID, replaced), versionMarkdown(t, service.store, artifactID, approved))
					}
					if approvedAtVersion(t, service, artifactID, replaced) {
						t.Fatalf("the approval of formula y in version %d carried to version %d, which holds the text $y$", approved, replaced)
					}
				})
				t.Run("literal dollars respelled for the saving build's grammar", func(t *testing.T) {
					service, artifactID := newTestService(t)
					service.settle = time.Hour
					seedServiceText(t, service, artifactID, "Placeholder.\n")
					editLiveTree(t, service, artifactID, setText("Literal $x$."))
					approved := saveOnMathBuild(t, writer.creating, service, artifactID, alice)
					approveStoredVersion(t, service.store, artifactID, approved, "alice")
					leaveTheWritersBuild(t, service, artifactID)
					onMathBuild(t, reader.creating)
					editLiveTree(t, service, artifactID, setText("Literal $x$, edited."))
					edited := saveOnMathBuild(t, false, service, artifactID, alice)
					editLiveTree(t, service, artifactID, setText("Literal $x$."))
					restored := saveOnMathBuild(t, false, service, artifactID, alice)
					if writer.creating != reader.creating && versionMarkdown(t, service.store, artifactID, restored) == versionMarkdown(t, service.store, artifactID, approved) {
						t.Fatalf("both builds stored %q: the row needs the two grammars' spellings", versionMarkdown(t, service.store, artifactID, approved))
					}
					if approvedAtVersion(t, service, artifactID, edited) || !approvedAtVersion(t, service, artifactID, restored) {
						t.Fatalf("approval at the edit %d: %t, at the restore %d: %t; want it carried to the restore alone",
							edited, approvedAtVersion(t, service, artifactID, edited), restored, approvedAtVersion(t, service, artifactID, restored))
					}
				})
			})
		}
	}
}

// Answering an ask changes its server-owned attributes, but replacing a formula with the same
// bytes as text changes the document's grammar too. Neither the approval nor the approval
// request's turn carries across that change.
func TestMathAskAnswerDoesNotHideAGrammarChangeFromApprovalCarry(t *testing.T) {
	// Not parallel: seedHoldingMath changes the process-wide creation policy.
	const paragraph = "Pay $y$ now."
	service, artifactID := seedHoldingMath(t, paragraph+"\n\n:::ask{#ship urgency=\"med\" multiple=\"false\" state=\"open\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	assertShipAskRow(t, service, artifactID, "ship")
	approved := latestVersionNumber(t, service, artifactID)
	var approvedMarkdown string
	var approvedStamp int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, approved).Scan(&approvedMarkdown, &approvedStamp); err != nil {
		t.Fatal(err)
	}
	if approvedStamp != pmdoc.MathRendererVersion {
		t.Fatalf("the approved version %d is stamped %d, want the math renderer", approved, approvedStamp)
	}
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	request := openStoredApprovalAsk(t, service.store, artifactID, approved)

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: paragraph}}
		return tree
	})
	answerActAsk(t, service, artifactID, "ship", answerWithAct("alice", []string{"Ship"}, nil))
	settleCurrentGeneration(t, service, artifactID)
	replaced := latestVersionNumber(t, service, artifactID)
	if replaced != approved+1 {
		t.Fatalf("the edit and answer left version %d latest, want version %d", replaced, approved+1)
	}
	var replacedMarkdown string
	var replacedStamp int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, replaced).Scan(&replacedMarkdown, &replacedStamp); err != nil {
		t.Fatal(err)
	}
	if replacedStamp != pmdoc.RendererVersion {
		t.Fatalf("the text version %d is stamped %d, want the base renderer", replaced, replacedStamp)
	}
	approvedParagraph, _, _ := strings.Cut(approvedMarkdown, "\n\n")
	replacedParagraph, _, _ := strings.Cut(replacedMarkdown, "\n\n")
	if approvedParagraph != paragraph || replacedParagraph != approvedParagraph {
		t.Fatalf("the formula's first paragraph is %q and the text's is %q, want the same bytes %q",
			approvedParagraph, replacedParagraph, paragraph)
	}
	if approvedAtVersion(t, service, artifactID, replaced) {
		t.Errorf("the approval of formula y in version %d carried to version %d, which holds text", approved, replaced)
	}
	var version, requestedVersion int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select (approval -> 'documents' -> 0 ->> 'version')::int, (approval -> 'documents' -> 0 ->> 'requested_version')::int
		from asks where id = $1
	`, request).Scan(&version, &requestedVersion); err != nil {
		t.Fatal(err)
	}
	if version != replaced || requestedVersion != approved {
		t.Errorf("the request names version %d, requested at %d; want version %d, requested at %d",
			version, requestedVersion, replaced, approved)
	}
}

// A reopen carries an approval to the version a closed issue's settlement wrote, which carried
// nothing itself, where that version holds the approved text, each version read in the grammar its
// own stamp names (FollowClosedIssueVersions, restoresApprovedText). The closed issue's version is
// written on the build that creates math, so its stamp names the math grammar whatever it holds.
// The $-free text Context, approved on either build, is carried to it on every pair of builds,
// though where the read-only build approved it the two versions hold the same bytes under two
// stamps, and the read-only build renders the approved one in the base grammar. The text $y$
// approved and formula y written while closed are two texts, and carry nothing on any pair, though
// where the read-only build approved the text the two versions hold the same bytes.
func TestMathReopenCarryReadsEachVersionInItsGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	alice := model.Actor{Kind: "user", ID: "alice"}
	text := func(value string) func() []*pmdoc.Node {
		return func() []*pmdoc.Node { return []*pmdoc.Node{{Type: "text", Text: value}} }
	}
	holding := func(content func() []*pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Children = content()
			return tree
		}
	}
	for _, row := range []struct {
		name             string
		approved, closed func() []*pmdoc.Node
		carried          bool
	}{
		{"the $-free text Context in both versions", text("Context"), text("Context"), true},
		{"control: the text $y$ approved, formula y written while closed", text("Pay $y$ now."), inlineFormula, false},
	} {
		for _, writer := range mathBuilds {
			for _, reader := range mathBuilds {
				t.Run(row.name+"/approved on the "+writer.name+", reopened on the "+reader.name, func(t *testing.T) {
					service, artifactID := newTestService(t)
					service.settle = time.Hour
					seedServiceText(t, service, artifactID, "Placeholder.\n")
					editLiveTree(t, service, artifactID, holding(row.approved))
					approved := saveOnMathBuild(t, writer.creating, service, artifactID, alice)
					approveStoredVersion(t, service.store, artifactID, approved, "alice")
					leaveTheWritersBuild(t, service, artifactID)
					closed := func() int {
						defer pmdoc.CreateStagedForTest()()
						// A settlement versions only a text its latest version does not hold, and this
						// build holds Context approved on either build, so an edit stands between them.
						editLiveTree(t, service, artifactID, holding(text("Edited.")))
						edited := saveOnMathBuild(t, false, service, artifactID, alice)
						editLiveTree(t, service, artifactID, holding(row.closed))
						closeDOC1Ahead(t, service.store)
						settleCurrentGeneration(t, service, artifactID)
						if latest := latestVersionNumber(t, service, artifactID); latest != edited+1 {
							t.Fatalf("the closed issue's settlement left version %d the latest, want version %d", latest, edited+1)
						}
						return edited + 1
					}()
					approvedText, closedText := versionMarkdown(t, service.store, artifactID, approved), versionMarkdown(t, service.store, artifactID, closed)
					var stamp int
					if err := service.store.Pool.QueryRow(context.Background(), `
						select coalesce(renderer_version, 0) from artifact_versions where artifact_id = $1 and number = $2
					`, artifactID, closed).Scan(&stamp); err != nil || stamp != pmdoc.MathRendererVersion {
						t.Fatalf("the closed issue's version %d is stamped %d (%v), want %d", closed, stamp, err, pmdoc.MathRendererVersion)
					}
					if !writer.creating && closedText != approvedText {
						t.Fatalf("the closed issue's version stored %q, want the read-only approver's bytes %q: the row needs one text under two stamps", closedText, approvedText)
					}
					if approvedAtVersion(t, service, artifactID, closed) {
						t.Fatalf("the closed issue's settlement carried the approval to version %d, want it to carry nothing", closed)
					}
					onMathBuild(t, reader.creating)
					reopenTestIssue(t, service)
					if carried := approvedAtVersion(t, service, artifactID, closed); carried != row.carried {
						t.Fatalf("the reopen carried the approval of version %d (%q) to version %d (%q): %t, want %t",
							approved, approvedText, closed, closedText, carried, row.carried)
					}
				})
			}
		}
	}
}

// A person's edit notice is dropped only where the two versions differ in server-owned state
// alone, each version read by its own stamp. Formula y turned into the same bytes as text sends
// the notice on every pair of builds; the same text spelled in each build's grammar sends none.
func TestMathEditNoticeReadsEachVersionInItsGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	formula := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: inlineFormula()}}}
	for _, row := range []struct {
		name          string
		before, after *pmdoc.Node
		sent          int
	}{
		{"formula y replaced with the same bytes as text", formula, textDocument("Pay $y$ now."), 1},
		{"literal dollars respelled for each build's grammar", textDocument("Literal $x$."), textDocument("Literal $x$."), 0},
	} {
		for _, writer := range mathBuilds {
			for _, reader := range mathBuilds {
				t.Run(row.name+"/from the "+writer.name+", to the "+reader.name, func(t *testing.T) {
					before, beforeStamp := writtenOn(t, writer.creating, row.before)
					after, afterStamp := writtenOn(t, reader.creating, row.after)
					service, _ := newTestService(t)
					document := createIssueDocument(t, service.store, 3, "First.")
					addPersonsVersion(t, service.store, document, 2, after, model.Actor{Kind: "user", ID: "alice@example.com"})
					for _, version := range []struct {
						number   int
						markdown string
						stamp    *int
					}{{1, before, beforeStamp.Renderer}, {2, after, afterStamp.Renderer}} {
						if _, err := service.store.Pool.Exec(context.Background(), `
							update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
						`, document, version.number, version.markdown, version.stamp); err != nil {
							t.Fatal(err)
						}
					}
					onMathBuild(t, reader.creating)
					sent, err := service.sendDueEditNotices(context.Background())
					if err != nil || sent != row.sent || len(humanEdits(t, service.store, document)) != row.sent {
						t.Fatalf("from %q at %d to %q at %d: sweep sent %d (%v), want %d", before, *beforeStamp.Renderer, after, *afterStamp.Renderer, sent, err, row.sent)
					}
				})
			}
		}
	}
}

// The block index keeps a block's changed version where its text holds the same tree, in one
// document across one change of grammar. The paragraph Lead., whose markdown holds no `$`, reads
// alike in either grammar and keeps the version it changed in. The paragraph whose markdown is
// exactly `$x$` in both versions - formula x in the math grammar, then the text $x$ in the base
// grammar on the read-only build - takes the later version on every pair of builds.
func TestMathBlockIndexTakesTheVersionOfABlockWhoseGrammarChangedItsTree(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	changedVersion := func(t *testing.T, service *Service, artifactID, blockID string) int {
		t.Helper()
		var version int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select changed_version from document_blocks where artifact_id = $1 and block_id = $2
		`, artifactID, blockID).Scan(&version); err != nil {
			t.Fatalf("read the changed version of block %s: %v", blockID, err)
		}
		return version
	}
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("indexed on the "+writer.name+", then on the "+reader.name, func(t *testing.T) {
				service, artifactID := seedHoldingMath(t, "Lead.\n\n$x$\n")
				live := liveTree(t, service, artifactID)
				lead, formula := live.Children[0].ID(), live.Children[1].ID()
				func() {
					if writer.creating {
						defer pmdoc.CreateStagedForTest()()
					}
					snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
				}()
				first := latestVersionNumber(t, service, artifactID)
				leaveTheWritersBuild(t, service, artifactID)
				onMathBuild(t, reader.creating)
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children = []*pmdoc.Node{{Type: "text", Text: "$x$"}}
					return tree
				})
				snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
				second := latestVersionNumber(t, service, artifactID)
				if second != first+1 {
					t.Fatalf("the formula replaced with text wrote no version after version %d", first)
				}
				before, after := versionMarkdown(t, service.store, artifactID, first), versionMarkdown(t, service.store, artifactID, second)
				if before != "Lead.\n\n$x$\n" || !reader.creating && after != before {
					t.Fatalf("versions %d and %d hold %q and %q, want the block `$x$` in the same bytes on the read-only build", first, second, before, after)
				}
				t.Run("the $-free paragraph Lead. keeps its version", func(t *testing.T) {
					if got := changedVersion(t, service, artifactID, lead); got != first {
						t.Errorf("the unchanged paragraph Lead. changed at version %d, want version %d", got, first)
					}
				})
				t.Run("the paragraph $x$ takes the new version", func(t *testing.T) {
					if got := changedVersion(t, service, artifactID, formula); got != second {
						t.Errorf("the paragraph whose formula x became the text $x$ changed at version %d, want version %d", got, second)
					}
				})
			})
		}
	}
}

// Settlement versions a document where one transaction turns its last formula into the same
// bytes as text: the room's commit note counts a change of the grammar the rendering is written in
// as a change of content (layoutRendering.sameAs), so the settlement's test of an update since
// the latest version (contentChangedSinceVersion) sees it, and the version it writes rebuilds with
// no formula, on every pair of builds. The control, an update that leaves both the bytes and the
// grammar alone - a paragraph's block id, which no rendering writes - is still no content change,
// and the settlement after it writes no version.
func TestMathSettlementVersionsAFormulaReplacedWithTheSameBytesAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("settled on the "+writer.name+", changed on the "+reader.name, func(t *testing.T) {
				service, artifactID, database, persist, _ := seedRebuildableMath(t, "$y$\n")
				func() {
					if writer.creating {
						defer pmdoc.CreateStagedForTest()()
					}
					settleCurrentGeneration(t, service, artifactID)
				}()
				first := latestVersionNumber(t, service, artifactID)
				if stored := versionMarkdown(t, database, artifactID, first); stored != "$y$\n" {
					t.Fatalf("the settled formula is version %d %q, want $y$", first, stored)
				}
				leaveTheWritersBuild(t, service, artifactID)
				onMathBuild(t, reader.creating)
				t.Run("control: a block id alone is no content change", func(t *testing.T) {
					editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
						setBlockID(tree.Children[0], "formula-paragraph")
						return tree
					})
					settleCurrentGeneration(t, service, artifactID)
					if latest := latestVersionNumber(t, service, artifactID); latest != first {
						t.Fatalf("a block id change alone wrote version %d after version %d", latest, first)
					}
				})
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "$y$"}}
					return tree
				})
				want := liveTree(t, service, artifactID)
				settleCurrentGeneration(t, service, artifactID)
				if latest := latestVersionNumber(t, service, artifactID); latest != first+1 {
					t.Fatalf("settling formula y replaced with the text $y$ left version %d, want version %d", latest, first+1)
				}
				leaveTheWritersBuild(t, service, artifactID)
				persist.invalid = true
				if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
					t.Fatal(err)
				}
				if back := persistedProofTree(t, database, artifactID); !back.Equal(want) {
					got, _ := back.JSON()
					t.Fatalf("rebuilding the settled literal dollars gave %s, want the text $y$", got)
				}
			})
		}
	}
}

// A tree holding a value no document token encodes still stores the renderer version of the
// grammar its writer chose: only the token is left out, so a math-grammar version of it reads its
// formula back by its stamp, and a base-grammar one its dollars as text.
func TestMathRenderStampKeepsTheWriterGrammarOfATreeNoTokenEncodes(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, row := range []struct {
		name    string
		content func() []*pmdoc.Node
		math    bool
	}{
		{"existing formula", inlineFormula, true},
		{"text dollars", func() []*pmdoc.Node { return []*pmdoc.Node{{Type: "text", Text: "Pay $y$ now."}} }, false},
	} {
		for _, writer := range mathBuilds {
			t.Run(row.name+"/written on the "+writer.name, func(t *testing.T) {
				tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
					{Type: "paragraph", Children: row.content()},
					{Type: "paragraph", Attrs: unencodableTokenAttrs(t), Children: []*pmdoc.Node{{Type: "text", Text: "Unindexed."}}},
				}}
				if _, err := nodeToken(tree); err == nil {
					t.Fatal("the fixture's tree has a document token; the row needs one with none")
				}
				markdown, stamp := writtenOn(t, writer.creating, tree)
				want := pmdoc.RendererVersion
				if writer.creating || row.math {
					want = max(pmdoc.RendererVersion, pmdoc.MathRendererVersion)
				}
				if stamp.Token != nil || *stamp.Renderer != want {
					t.Fatalf("rendered %q received the stamp %+v, want no token and renderer version %d", markdown, stamp, want)
				}
				back, err := pmdoc.ParseStoredRendering(markdown, stamp.Renderer)
				if err != nil {
					t.Fatal(err)
				}
				formulas := 0
				pmdoc.Walk(back, func(node *pmdoc.Node) bool {
					if node.Type == "math_inline" {
						formulas++
					}
					return true
				})
				if wantFormulas := map[bool]int{true: 1, false: 0}[row.math]; formulas != wantFormulas {
					t.Fatalf("%q at renderer %d reads back %d formulas, want %d", markdown, *stamp.Renderer, formulas, wantFormulas)
				}
			})
		}
	}
}

// The stored-order check reads each version by its stamp. A version holding the text $y$ where the
// fold holds formula y is a mismatch on every pair of builds, though the read-only writer's bytes
// are the fold's. A version holding text in one grammar's spelling where the fold renders the
// same text in the other grammar is clean.
func TestMathStoredOrderReadsEachVersionInItsGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, row := range []struct {
		name, fold string
		foldMath   bool
		version    *pmdoc.Node
		clean      bool
	}{
		{"the text $y$ against formula y", "$y$\n", true, textDocument("$y$"), false},
		{"literal dollars in either grammar's spelling", "Literal $x$.\n", false, textDocument("Literal $x$."), true},
	} {
		for _, writer := range mathBuilds {
			for _, reader := range mathBuilds {
				t.Run(row.name+"/written on the "+writer.name+", checked on the "+reader.name, func(t *testing.T) {
					var history *craftedHistory
					func() {
						if row.foldMath {
							defer pmdoc.CreateStagedForTest()()
						}
						history = newCraftedHistory(t, row.fold)
					}()
					markdown, stamp := writtenOn(t, writer.creating, row.version)
					history.version(markdown, 1)
					if _, err := history.database.Pool.Exec(context.Background(), `
						update artifact_versions set renderer_version = $2
						where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
					`, history.artifactID, stamp.Renderer); err != nil {
						t.Fatal(err)
					}
					onMathBuild(t, reader.creating)
					report := history.check(time.Time{})
					if row.clean {
						if !report.Clean() || report.VersionsChecked != 1 {
							t.Fatalf("%q at renderer %d: report = %+v, want a clean check of the one version", markdown, *stamp.Renderer, report)
						}
						return
					}
					if mismatch := onlyMismatch(t, report, StoredOrderVersion); mismatch.Version != 2 || mismatch.DocUpdateVersion != 1 || !mismatch.FoldRenders {
						t.Fatalf("%q at renderer %d: mismatch = %+v, want version 2 at update 1 holding another tree than the fold", markdown, *stamp.Renderer, mismatch)
					}
				})
			}
		}
	}
}

// A Keep sums the section in the grammar the keeper read, not the grammar of the version it
// names. A formula replaced with equal bytes as text, or literal dollars kept on a reading build
// of a creating build's stamped version and then replaced with a formula, leaves no matching
// kept_text_sum. The decision retains alice's kept_by and waits for review. Unchanged formulas,
// literal dollars respelled for another grammar and a dollar-free section calling a footnote
// retain their Keeps.
func TestMathDecisionKeepSumsTheSectionInTheGrammarItsKeeperRead(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	alice := model.Actor{Kind: "user", ID: "alice"}
	// sectionHolding puts content in the paragraph after the section's heading.
	sectionHolding := func(content func() []*pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[2].Children = content()
			return tree
		}
	}
	textRun := func(value string) func() []*pmdoc.Node {
		return func() []*pmdoc.Node { return []*pmdoc.Node{{Type: "text", Text: value}} }
	}
	for _, row := range []struct {
		name           string
		kept, now      func() []*pmdoc.Node
		keptMath, sums bool
		// after is the markdown the section holds after that paragraph.
		after              string
		keepOnReadingBuild bool
		// formulaAtConversion says the document holds a formula when the conversion runs.
		formulaAtConversion bool
	}{
		{name: "formula y replaced with the same bytes as text", kept: inlineFormula, now: textRun("Pay $y$ now."),
			keptMath: true, sums: false, keepOnReadingBuild: false, formulaAtConversion: false},
		{name: "text kept on the reading build replaced with formula y", kept: textRun("Pay $y$ now."), now: inlineFormula,
			keptMath: false, sums: false, keepOnReadingBuild: true, formulaAtConversion: true},
		{name: "formula y kept as a formula", kept: inlineFormula,
			keptMath: true, sums: true, keepOnReadingBuild: false, formulaAtConversion: true},
		{name: "literal dollars in either grammar's spelling", kept: textRun("Pay $x$ now."),
			keptMath: false, sums: true, keepOnReadingBuild: false, formulaAtConversion: false},
		{name: "a dollar-free section that calls a footnote", kept: textRun("Pay now."),
			after:    "\nSee the memo.[^1]\n\n[^1]: The memo prices the rollout.\n",
			keptMath: false, sums: true, keepOnReadingBuild: false, formulaAtConversion: false},
	} {
		for _, writer := range mathBuilds {
			for _, reader := range mathBuilds {
				// A build that creates no math cannot write a math_inline node and refuses to convert a
				// document that holds one, so such a row converts on the creating build only.
				if row.formulaAtConversion && !reader.creating {
					continue
				}
				t.Run(row.name+"/written on the "+writer.name+", converted on the "+reader.name, func(t *testing.T) {
					ctx := context.Background()
					issue := newRestoreIssue(t, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
					decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
						"# Decisions\n\n## The rollout is priced\n\nPlaceholder.\n"+row.after)
					sections := decisionSectionsOf(liveTree(t, issue.service, decisions))
					if len(sections) != 1 {
						t.Fatalf("the decisions document's sections are %+v, want one", sections)
					}
					heading := sections[0].headingID()
					func() {
						if row.keptMath {
							defer pmdoc.CreateStagedForTest()()
						}
						editLiveTree(t, issue.service, decisions, sectionHolding(row.kept))
					}()
					func() {
						if writer.creating {
							defer pmdoc.CreateStagedForTest()()
						}
						snapshotAndCommitVersion(t, issue.service, decisions, alice)
					}()
					var section HeadingDecision
					func() {
						if writer.creating && !row.keepOnReadingBuild {
							defer pmdoc.CreateStagedForTest()()
						}
						var found bool
						var err error
						if section, found, err = issue.service.DecisionHeading(ctx, issue.database.Pool, decisions, heading); err != nil || !found {
							t.Fatalf("the heading %s reads the section %+v (%t, %v)", heading, section, found, err)
						}
					}()
					kept := latestVersionNumber(t, issue.service, decisions)
					if stored := versionMarkdown(t, issue.database, decisions, kept); row.keepOnReadingBuild && writer.creating {
						var stamp *int
						if err := issue.database.Pool.QueryRow(ctx, `
							select renderer_version from artifact_versions where artifact_id = $1 and number = $2
						`, decisions, kept).Scan(&stamp); err != nil || !pmdoc.StampReadsMath(stamp) ||
							!strings.Contains(stored, `Pay \$y\$ now.`) || !strings.Contains(section.Text, "Pay $y$ now.") {
							t.Fatalf("the reading build kept %q of version %d holding %q stamped %v (%v); want literal dollars read in the base grammar from a math-stamped version",
								section.Text, kept, stored, stamp, err)
						}
					} else if !strings.Contains(stored, section.Text) {
						t.Fatalf("version %d %q holds no kept section text %q", kept, stored, section.Text)
					}
					if _, err := issue.database.Pool.Exec(ctx, `
						insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
						values ($1::uuid, $2, $3, $4, 'alice')
					`, decisions, heading, section.TextSHA256, kept); err != nil {
						t.Fatalf("write alice's Keep of %s: %v", heading, err)
					}
					leaveTheWritersBuild(t, issue.service, decisions)
					onMathBuild(t, reader.creating)
					if row.now != nil {
						func() {
							if row.keepOnReadingBuild {
								defer pmdoc.CreateStagedForTest()()
							}
							editLiveTree(t, issue.service, decisions, sectionHolding(row.now))
						}()
						snapshotAndCommitVersion(t, issue.service, decisions, alice)
					}
					if now, found, err := issue.service.DecisionHeading(ctx, issue.database.Pool, decisions, heading); err != nil || !found {
						t.Fatalf("the heading %s reads no section now (%v)", heading, err)
					} else if !row.sums && (row.keepOnReadingBuild || !reader.creating) && now.Text != section.Text {
						t.Fatalf("the section now %q differs from kept text %q; this row needs identical bytes", now.Text, section.Text)
					}
					if result := issue.run(true); result.Decisions != 1 || !result.Retired {
						t.Fatalf("the conversion did %+v, want the section a decision and the document retired", result)
					}
					address := issue.movedTo(decisions)[issue.refKey(decisions)+"#"+heading]
					if address == "" {
						t.Fatalf("the conversion stated no move from the heading %s", heading)
					}
					keptBy, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.TupleKeptBy)
					if err != nil || len(keptBy) != 1 || keptBy[0].ToID != "alice" {
						t.Errorf("the decision %s holds the kept_by tuples %+v (%v), want one to alice", address, keptBy, err)
					}
					keptSum, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, address, refs.ValueKeptTextSum)
					if want := map[bool]int{true: 1, false: 0}[row.sums]; err != nil || len(keptSum) != want {
						t.Errorf("the decision %s holds the kept_text_sum values %+v (%v), want %d", address, keptSum, err, want)
					}
					read, err := decisionread.Decisions(ctx, issue.database.Pool, alice,
						[]decisionread.Node{{Kind: refs.BlockNodeKind, ID: address}})
					if err != nil || len(read) != 1 {
						t.Fatalf("read the converted decision: %+v, %v", read, err)
					}
					if read[0].WaitingReview == row.sums || row.sums && (read[0].Kept == nil || read[0].Kept.TextSHA256 != read[0].TextSHA256) {
						t.Errorf("the converted decision reads %+v, want matching Keep %t", read[0], row.sums)
					}
				})
			}
		}
	}
}

// An upload that re-saves existing math without changing it has no rendered write tree, but its
// parse holds the real read-back. Its version must keep the writer's grammar without borrowing
// the read-back's block ids as the live document's token. The saved row rebuilds with both the
// formula and the literal dollars intact on every pair of builds. On a build that creates no
// math, an upload that spells a held formula's bytes as text renders those bytes in the other
// grammar, so it is no unchanged upload: the room takes the text, and its version reads as text
// by its stamp.
func TestMathUnchangedUploadKeepsTheWriterGrammarAcrossBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const markdown = "Pay $y$ beside \\$x\\$.\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("re-saved on the "+writer.name+", rebuilt on the "+reader.name, func(t *testing.T) {
				service, artifactID, database, persist, tree := seedRebuildableMath(t, markdown)
				var uploaded WrittenText
				func() {
					if writer.creating {
						defer pmdoc.CreateStagedForTest()()
					}
					snapshotAndCommitVersion(t, service, artifactID, alice)
					before := latestVersionNumber(t, service, artifactID)
					if err := joinedWrite(service, func(ctx context.Context) (err error) {
						uploaded, err = WriteDocumentText(ctx, service, artifactID, markdown, alice, nil, false, nil)
						if err == nil && ledgerFrom(ctx).writtenRendering(artifactID).tree != nil {
							t.Fatal("the unchanged upload wrote a tree; this row needs the read-back-only stamp")
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if uploaded.Version.Number != before+1 || uploaded.Renderer == nil ||
						*uploaded.Renderer != max(pmdoc.RendererVersion, pmdoc.MathRendererVersion) {
						t.Fatalf("the unchanged upload returned version %+v stamped %v, want version %d in the math grammar",
							uploaded.Version, uploaded.Renderer, before+1)
					}
				}()
				var stored string
				var renderer *int
				var token *string
				if err := database.Pool.QueryRow(context.Background(), `
					select markdown, renderer_version, document_token from artifact_versions
					where artifact_id = $1 and number = $2
				`, artifactID, uploaded.Version.Number).Scan(&stored, &renderer, &token); err != nil {
					t.Fatal(err)
				}
				if stored != markdown || renderer == nil || *renderer != max(pmdoc.RendererVersion, pmdoc.MathRendererVersion) || token != nil {
					t.Fatalf("the unchanged upload stored %q stamped %v with token %v, want math-grammar markdown and no token",
						stored, renderer, token)
				}
				leaveTheWritersBuild(t, service, artifactID)
				onMathBuild(t, reader.creating)
				persist.invalid = true
				if report, saved, err := rebuildDocument(t, service, artifactID, nil); err != nil || saved.Wrote || report.SourceVersion != uploaded.Version.Number {
					t.Fatalf("rebuild the unchanged upload: report=%+v, wrote=%t, error=%v", report, saved.Wrote, err)
				}
				if back := persistedProofTree(t, database, artifactID); !back.Equal(tree) {
					got, _ := back.JSON()
					t.Fatalf("rebuilding the unchanged upload lost formula y or literal $x$: %s", got)
				}
			})
		}
	}
	t.Run("the formula's bytes uploaded as text on the reading build", func(t *testing.T) {
		const text = "Pay $y$."
		service, artifactID, database, _, _ := seedRebuildableMath(t, text+"\n")
		snapshotAndCommitVersion(t, service, artifactID, alice)
		var uploaded WrittenText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			uploaded, err = WriteDocumentText(ctx, service, artifactID, "Pay \\$y\\$.\n", alice, nil, false, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// The bytes stay the same, but the grammar change must count as a content update.
		assertStoredOrder(t, service, artifactID)
		// readsAsText reports whether tree holds the text `Pay $y$.` and no formula.
		readsAsText := func(tree *pmdoc.Node) bool {
			formula := false
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				formula = formula || node.Type == "math_inline"
				return true
			})
			return !formula && pmdoc.TextContent(tree) == text
		}
		room := liveTree(t, service, artifactID)
		if room == nil {
			t.Fatal("the room holds no tree after the upload")
		}
		if !readsAsText(room) {
			got, _ := room.JSON()
			t.Errorf("the room holds %s after the upload, want the text %q and no formula", got, text)
		}
		var stored string
		var renderer *int
		if err := database.Pool.QueryRow(context.Background(), `
			select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2
		`, artifactID, uploaded.Version.Number).Scan(&stored, &renderer); err != nil {
			t.Fatal(err)
		}
		if stored != text+"\n" {
			t.Fatalf("the upload stored %q, want the snapshot's exact bytes %q", stored, text+"\n")
		}
		read, err := pmdoc.ParseStoredRendering(stored, renderer)
		if err != nil {
			t.Fatalf("read the upload's version %q stamped %v by its stamp: %v", stored, renderer, err)
		}
		if !readsAsText(read) {
			got, _ := read.JSON()
			t.Errorf("the upload's version stores %q stamped %v, which its stamp reads as %s, want the text %q",
				stored, renderer, got, text)
		}
	})
}

// Window reconstruction reads stored text by its stamp and compares each dollar-bearing block
// only within its grammar. Both resident and cold cached reads must carry the live grammar.
func TestMathWindowReconstructionReadsEachVersionsGrammarAcrossBuilds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("written on the "+writer.name+", windowed on the "+reader.name, func(t *testing.T) {
				t.Run("native display formula with an unsettled paragraph", func(t *testing.T) {
					const stored = "$$\nx\n$$\n"
					service, artifactID := seedHoldingMath(t, stored)
					formula := liveTree(t, service, artifactID).Children[0].ID()
					saved := saveOnMathBuild(t, writer.creating, service, artifactID, alice)
					var stamp int
					if err := service.store.Pool.QueryRow(ctx, `
						select renderer_version from artifact_versions where artifact_id = $1 and number = $2
					`, artifactID, saved).Scan(&stamp); err != nil || stamp != pmdoc.MathRendererVersion {
						t.Fatalf("the stored display formula is stamped %d (%v), want the math renderer", stamp, err)
					}
					leaveTheWritersBuild(t, service, artifactID)
					onMathBuild(t, reader.creating)
					editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
						tree.Children = append(tree.Children, paragraphNode("later", "Later."))
						return tree
					})
					requireMathVersionWindows(t, service, artifactID, stored, []string{formula})
					markdown, blocks := heldBlocksOf(t, service, artifactID)
					if len(blocks) != 1 || blocks[0].Type != "math_block" || markdown[blocks[0].From:blocks[0].To] != "$$\nx\n$$" {
						t.Fatalf("the stored display formula reconstructed as %q with blocks %+v", markdown, blocks)
					}
				})

				t.Run("live literal dollars cannot name a stored formula", func(t *testing.T) {
					const stored = "$x$\n\nControl.\n"
					service, artifactID := seedHoldingMath(t, stored)
					control := liveTree(t, service, artifactID).Children[1].ID()
					saveOnMathBuild(t, writer.creating, service, artifactID, alice)
					// No row holds the version's text, so both blocks must match by live text.
					if _, err := service.store.Pool.Exec(ctx, `
						update document_blocks set text_sha256 = $2 where artifact_id = $1
					`, artifactID, refs.BlockTextSum("No matching indexed text.")); err != nil {
						t.Fatal(err)
					}
					leaveTheWritersBuild(t, service, artifactID)
					onMathBuild(t, reader.creating)
					editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
						tree.Children[0] = paragraphNode("live-literal", "$x$")
						return tree
					})
					// On the reading build the live and stored bytes are equal. Their grammars
					// are not, so windowDocument must not use the live blocks as the version's.
					requireMathVersionWindows(t, service, artifactID, stored, []string{control})
				})

				for _, mode := range []string{"aligned row", "unplaced row"} {
					t.Run("indexed literal dollars cannot name a stored formula/"+mode, func(t *testing.T) {
						const stored = "$x$\n\nControl.\n"
						service, artifactID := seedHoldingMath(t, stored)
						tree := liveTree(t, service, artifactID)
						formula, control := tree.Children[0].ID(), tree.Children[1].ID()
						earlier := latestVersionNumber(t, service, artifactID)
						saveOnMathBuild(t, writer.creating, service, artifactID, alice)
						// The row's changed version, not the latest version, supplies its grammar.
						// Exercise both a stamped base version and an unstamped one.
						var stamp *int
						if mode == "aligned row" {
							base := 4
							stamp = &base
						}
						if _, err := service.store.Pool.Exec(ctx, `
							update artifact_versions set markdown = $3, renderer_version = $4
							where artifact_id = $1 and number = $2
						`, artifactID, earlier, stored, stamp); err != nil {
							t.Fatal(err)
						}
						if _, err := service.store.Pool.Exec(ctx, `
							update document_blocks set changed_version = $2 where artifact_id = $1
						`, artifactID, earlier); err != nil {
							t.Fatal(err)
						}
						leaveTheWritersBuild(t, service, artifactID)
						onMathBuild(t, reader.creating)
						editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
							if mode == "aligned row" {
								tree.Children[0] = paragraphNode(formula, "Changed.")
							} else {
								tree.Children = tree.Children[1:]
							}
							return tree
						})
						requireMathVersionWindows(t, service, artifactID, stored, []string{control})
					})
				}

				for _, stampName := range []string{"base stamp", "no stamp"} {
					t.Run("stored literal dollars keep the "+stampName, func(t *testing.T) {
						const stored = "$x$\n\nControl.\n"
						service, artifactID := seedHoldingMath(t, stored)
						control := liveTree(t, service, artifactID).Children[1].ID()
						saveOnMathBuild(t, writer.creating, service, artifactID, alice)
						editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
							tree.Children = append(tree.Children, paragraphNode("saved", "Saved."))
							return tree
						})
						saved := saveOnMathBuild(t, writer.creating, service, artifactID, alice)
						var stamp *int
						if stampName == "base stamp" {
							base := 4
							stamp = &base
						}
						if _, err := service.store.Pool.Exec(ctx, `
							update artifact_versions set markdown = $3, renderer_version = $4
							where artifact_id = $1 and number = $2
						`, artifactID, saved, stored, stamp); err != nil {
							t.Fatal(err)
						}
						leaveTheWritersBuild(t, service, artifactID)
						onMathBuild(t, reader.creating)
						editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
							tree.Children[2] = paragraphNode("later", "Later.")
							return tree
						})
						want := stored
						if reader.creating {
							want = "\\$x\\$\n\nControl.\n"
						}
						requireMathVersionWindows(t, service, artifactID, want, []string{control})
					})
				}
			})
		}
	}
}

// requireMathVersionWindows checks the held rendering and the retained windows consumers read,
// first from the resident read cache and then from the cold cache, without settling the edit.
func requireMathVersionWindows(t *testing.T, service *Service, artifactID, want string, wantIDs []string) {
	t.Helper()
	ctx := context.Background()
	waitForLandedAppends(t, service, artifactID)
	for _, mode := range []string{"resident", "cold"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "cold" {
				closeDocumentRoom(t, service, artifactID)
			}
			markdown, blocks := heldBlocksOf(t, service, artifactID)
			var ids []string
			for _, block := range blocks {
				ids = append(ids, block.ID)
			}
			if markdown != want || !slices.Equal(ids, wantIDs) {
				t.Fatalf("%s reconstruction = %q under %v, want %q under %v", mode, markdown, ids, want, wantIDs)
			}
			if windowed, err := service.windowDocument(ctx, artifactID); err != nil || !windowed {
				t.Fatalf("%s windowDocument = %t, %v", mode, windowed, err)
			}
			windows := windowsOf(t, service.store, refs.DocumentWindowKind, artifactID)
			texts := windowTextsOf(t, service.store, refs.DocumentWindowKind, artifactID)
			if len(windows) == 0 {
				t.Fatalf("%s reconstruction left no retained window", mode)
			}
			covered := make(map[string]bool)
			for id, covers := range windows {
				if strings.Contains(texts[id], "Later.") || strings.Contains(texts[id], "Changed.") {
					t.Fatalf("window %s holds unsettled text: %q", id, texts[id])
				}
				for _, blockID := range covers {
					if !slices.Contains(wantIDs, blockID) {
						t.Fatalf("window %s lends a stored block to %s: %v, want only %v", id, blockID, covers, wantIDs)
					}
					covered[blockID] = true
				}
			}
			for _, block := range blocks {
				foundText := false
				for _, text := range texts {
					foundText = foundText || strings.Contains(text, markdown[block.From:block.To])
				}
				if !covered[block.ID] || !foundText {
					t.Fatalf("%s block %s has no retained coverage or source: covers=%v, texts=%q", mode, block.ID, windows, texts)
				}
			}
		})
	}
}

// A version's windows use its stored grammar even while its live document is ahead. A display
// formula saved by either build keeps its source and block id on either reader; reading its
// lines as a base-grammar paragraph would flatten the source and leave no covered block.
func TestMathHeldVersionBlocksReadTheVersionInItsGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	const formula = "$$\nx\n$$\n"
	for _, writer := range mathBuilds {
		for _, reader := range mathBuilds {
			t.Run("saved on the "+writer.name+", windowed on the "+reader.name, func(t *testing.T) {
				service, artifactID := seedHoldingMath(t, formula)
				formulaID := liveTree(t, service, artifactID).Children[0].ID()
				func() {
					if writer.creating {
						defer pmdoc.CreateStagedForTest()()
					}
					snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
				}()
				version := latestVersionNumber(t, service, artifactID)
				if stored := versionMarkdown(t, service.store, artifactID, version); stored != formula {
					t.Fatalf("version %d holds %q, want %q", version, stored, formula)
				}
				leaveTheWritersBuild(t, service, artifactID)
				onMathBuild(t, reader.creating)
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Later."}}})
					return tree
				})
				waitForLandedAppends(t, service, artifactID)
				closeDocumentRoom(t, service, artifactID)

				markdown, blocks := heldBlocksOf(t, service, artifactID)
				if markdown != formula {
					t.Errorf("the held version renders %q, want the formula as version %d stores it, %q", markdown, version, formula)
				}
				if len(blocks) != 1 || blocks[0].ID != formulaID ||
					strings.TrimSpace(markdown[blocks[0].From:blocks[0].To]) != strings.TrimSpace(formula) {
					t.Errorf("the held version's blocks are %#v over %q, want one block %s holding the formula", blocks, markdown, formulaID)
				}
			})
		}
	}
}
