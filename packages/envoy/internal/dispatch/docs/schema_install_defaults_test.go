//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func calloutDefaults(t *testing.T, kind, title any) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for _, typ := range schema.Types {
		if typ.Name != "callout" {
			continue
		}
		for index := range typ.Attributes {
			switch attribute := &typ.Attributes[index]; attribute.Name {
			case "kind":
				attribute.Default = kind
			case "title":
				attribute.Default = title
			}
		}
	}
	return schema
}

func installCalloutDefaults(t *testing.T, kind, title any) {
	t.Helper()
	if err := pmdoc.Install(calloutDefaults(t, kind, title)); err != nil {
		t.Errorf("install the schema whose callouts have the kind %v and the title %v by default: %v", kind, title, err)
	}
}

func installCalloutWithoutTitle(t *testing.T, kind any) {
	t.Helper()
	schema := calloutDefaults(t, kind, nil)
	for index := range schema.Types {
		if typ := &schema.Types[index]; typ.Name == "callout" {
			typ.Attributes = slices.DeleteFunc(slices.Clone(typ.Attributes), func(attribute pmdoc.BlockAttribute) bool { return attribute.Name == "title" })
		}
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Errorf("install the schema whose callouts have no title: %v", err)
	}
}

func installAtSchemaCheck(t *testing.T, service *Service, at int32, install func()) {
	t.Helper()
	var checks atomic.Int32
	service.OnWriteSchemaCheckForTest(func() {
		if checks.Add(1) == at {
			install()
		}
	})
	testcleanup.Add(t, func() {
		service.OnWriteSchemaCheckForTest(nil)
		if checks.Load() < at {
			t.Errorf("the write checked its schema %d times, want the install at check %d", checks.Load(), at)
		}
	})
}

func installBeforeSettlementsVersionRead(t *testing.T, service *Service, install func()) {
	t.Helper()
	var reads atomic.Int32
	service.afterSettleAuthorsTake = func(string) {
		if reads.Add(1) == 2 {
			install()
		}
	}
	testcleanup.Add(t, func() {
		if reads.Load() < 2 {
			t.Errorf("the settlement read its document %d times, want the install before its version's read", reads.Load())
		}
	})
}

func requireMovedDefaults(t *testing.T, service *Service, id, kind, stored string) {
	t.Helper()
	want, _, err := renderTreeWithOffsets(liveTree(t, service, id))
	if err != nil {
		t.Fatalf("render the room under the installed schema: %v", err)
	}
	if stored != want || strings.Count(stored, ` kind="`+kind+`"`) != 2 || strings.Count(stored, ` title="Draft"`) != 2 {
		t.Errorf("the version holds\n%s\nwant the room's text under the installed schema alone, its callouts of the kind %s and titled Draft\n%s", stored, kind, want)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionThatAnInstallMovesADefaultOfReadsItsDocumentAgain(t *testing.T) {
	named := func(ctx context.Context, service *Service, id string, _ *model.EditPrecondition) error {
		_, err := service.NamedVersion(ctx, id, "Named across an install", reuseAgent)
		return err
	}
	upload := func(ctx context.Context, service *Service, id string, base *model.EditPrecondition) error {
		stored, err := service.ReplaceText(ctx, id, strings.Replace(calloutsDocument, "Last paragraph.", "Last paragraph, uploaded.", 1), reuseAgent, base)
		if err != nil {
			return err
		}
		ledger := ledgerFrom(ctx)
		_, err = ledger.QueueVersion(ctx, id, stored, []model.Actor{reuseAgent}, nil)
		return err
	}
	install := func() { installCalloutDefaults(t, "warning", "Draft") }
	for _, test := range []struct {
		name   string
		before string
		check  int32
		kind   string
		write  func(ctx context.Context, service *Service, id string, base *model.EditPrecondition) error
	}{
		{"a named version, before its first read", calloutsDocument, 0, "warning", named},
		{"a named version, after its first read", calloutsDocument, 1, "warning", named},
		{"the version of an upload beside a comment", "Outside paragraph.\n\nLast paragraph.\n", 1, "warning", upload},
		{"the version of an upload over callouts that the install moves", calloutsDocument, 1, "warning", upload},
		{"an edit's version, whose edit wrote the first schema's kind", calloutsDocument, 2, "note", func(ctx context.Context, service *Service, id string, _ *model.EditPrecondition) error {
			if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's line."}}, reuseAgent, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, id, reuseAgent)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
			service, id := newResidentReadService(t, test.before)
			placeUploadAnchors(t, service, id, []uploadAnchor{{MarkComment, "Outside paragraph."}})
			editAsBrowserPeer(t, service, id, 1, reuseBob, appendBlocks(t, "Bob's line.\n"))
			waitForLandedAppends(t, service, id)
			install()
			base := liveDocumentToken(t, service, id)
			installCalloutDefaults(t, "note", nil)
			versions, _ := documentRowCounts(t, service, id)
			if test.check > 0 {
				installAtSchemaCheck(t, service, test.check, install)
			}

			if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				if test.check == 0 {
					install()
				}
				return test.write(ctx, service, id, base)
			}); err != nil {
				t.Fatalf("the version across the install answered %v, want it stored", err)
			}
			if got, _ := documentRowCounts(t, service, id); got != versions+1 {
				t.Errorf("the write left %d versions, want one after the %d before it", got, versions)
			}
			number, stored := newestVersion(t, service, id)
			requireMovedDefaults(t, service, id, test.kind, stored)
			if token, held := versionTokens(t, service, id, number); token != held {
				t.Errorf("version %d holds the token %q, want the one of the document at that version, %s", number, token, held)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallThatMovesADefaultUnderASettlementsVersionHasItsDocumentReadAgain(t *testing.T) {
	for _, test := range []struct {
		name, line, kind string
		edit             func(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node
	}{
		{"after a stamp", askingFor("Which queue holds the drained jobs?"), "note", appendUnidentifiedBlocks},
		{"after no repair", "Bob's line.\n", "warning", appendBlocks},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
			service, id := newResidentReadService(t, calloutsDocument)
			settleNow(service, id)
			editAsBrowserPeer(t, service, id, 1, reuseBob, test.edit(t, test.line))
			waitForLandedAppends(t, service, id)
			versions, _ := documentRowCounts(t, service, id)
			installCalloutDefaults(t, "note", nil)
			installAtSchemaCheck(t, service, 1, func() { installCalloutDefaults(t, "warning", "Draft") })

			settleCurrentGeneration(t, service, id)

			requireRoomOpen(t, service, id, "after the overtaken settlement")
			number, stored := newestVersion(t, service, id)
			if got, _ := documentRowCounts(t, service, id); got != versions+1 {
				t.Errorf("the settlement left %d versions, want one after the %d before it", got, versions)
			}
			requireMovedDefaults(t, service, id, test.kind, stored)
			if token, held := versionTokens(t, service, id, number); token != held {
				t.Errorf("version %d holds the token %q, want the one of the document at that version, %s", number, token, held)
			}
			if test.name == "after a stamp" {
				if author := askAuthorByQuestion(t, service, id, "Which queue holds the drained jobs?"); author != reuseBob {
					t.Errorf("the question is by %+v, want bob, who typed it", author)
				}
			}
			settleNow(service, id)
			if again, _ := newestVersion(t, service, id); again != number {
				t.Errorf("the next settlement made version %d, want none after version %d", again, number)
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallThatMovesADefaultAfterASettlementsRepairsHasItsVersionReadAgain(t *testing.T) {
	const (
		beforeSettlement = "before the settlement"
		beforeFirstRead  = "after the repairs, before the version's first read"
		afterFirstRead   = "after the version's first read"
	)
	carol := model.Actor{Kind: "user", ID: "carol"}
	settle := func(t *testing.T, install string) (string, []model.Actor) {
		t.Helper()
		pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
		service, id := newUnreadableAskService(t)
		editAsBrowserPeer(t, service, id, 1, reuseBob, appendBlocks(t, "Bob's line.\n"))
		waitForLandedAppends(t, service, id)
		service.addConnection(id, 2, carol)
		typeAsCarol := func() { editAsPeer(t, service, id, appendBlocks(t, "Carol's line.\n")) }
		moved := func() {
			installCalloutDefaults(t, "warning", "Draft")
			typeAsCarol()
		}
		switch install {
		case beforeSettlement:
			moved()
		case beforeFirstRead:
			installBeforeSettlementsVersionRead(t, service, moved)
		case afterFirstRead:
			installBeforeSettlementsVersionRead(t, service, func() { installCalloutDefaults(t, "note", nil) })
			installAtSchemaCheck(t, service, 1, moved)
		}
		versions, _ := documentRowCounts(t, service, id)

		settleNow(service, id)

		requireRoomOpen(t, service, id, "after the settlement")
		number, stored := newestVersion(t, service, id)
		if got, _ := documentRowCounts(t, service, id); got != versions+1 || strings.Count(stored, "Which cache TTL?") != 1 {
			t.Errorf("the settlement left %d versions, the newest\n%s\nwant %d, the newest with the question", got, stored, versions+1)
		}
		requireMovedDefaults(t, service, id, "warning", stored)
		authors := versionAuthors(t, service.store, id, number)
		waitForLandedAppends(t, service, id)
		settleNow(service, id)
		if again, _ := newestVersion(t, service, id); again != number {
			t.Errorf("the next settlement made version %d, want none after version %d, which holds each edit", again, number)
		}
		return stored, authors
	}
	texts, authors := make(map[string]string), make(map[string][]model.Actor)
	for _, install := range []string{beforeSettlement, beforeFirstRead, afterFirstRead} {
		t.Run("the install and an edit "+install, func(t *testing.T) { texts[install], authors[install] = settle(t, install) })
		slices.SortFunc(authors[install], func(a, b model.Actor) int { return strings.Compare(a.ID, b.ID) })
	}
	if want := authors[beforeSettlement]; !slices.Contains(want, reuseBob) || !slices.Contains(want, carol) {
		t.Errorf("the undisturbed settlement credits %+v, want bob and carol among them", want)
	}
	for _, install := range []string{beforeFirstRead, afterFirstRead} {
		if texts[install] != texts[beforeSettlement] || !slices.Equal(authors[install], authors[beforeSettlement]) {
			t.Errorf("the settlement with the install %s stored, by %+v,\n%s\nwant, by %+v,\n%s",
				install, authors[install], texts[install], authors[beforeSettlement], texts[beforeSettlement])
		}
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACloseThatWritesNothingReadsItsDocumentAgainAfterAnInstallMovesADefault(t *testing.T) {
	pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
	service, id := newResidentReadService(t, calloutsDocument)
	settleNow(service, id)
	editAsBrowserPeer(t, service, id, 1, reuseBob, appendBlocks(t, "Bob's line.\n"))
	waitForLandedAppends(t, service, id)
	installCalloutDefaults(t, "note", nil)
	_, updates := documentRowCounts(t, service, id)
	installAtSchemaCheck(t, service, 2, func() { installCalloutDefaults(t, "warning", "Draft") })

	if _, err := closeIssue(t, service, id); err != nil {
		t.Fatalf("the close answered %v, want it taken", err)
	}

	if _, got := documentRowCounts(t, service, id); got != updates {
		t.Fatalf("the close stored %d updates, want none, so that it renders the tree it read", got-updates)
	}
	requireMovedDefaults(t, service, id, "warning", latestVersionMarkdown(t, service, id))
	var tokens int
	if err := service.store.Pool.QueryRow(t.Context(), `
		select count(*) from artifact_versions where artifact_id = $1 and document_token is not null
			and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, id).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Error("the close's version has no document token, want the token of the document it read again")
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionStoredAcrossAnInstallKeepsAnApprovalOnlyWhereItsTextSaysItsTree(t *testing.T) {
	installNote := func(t *testing.T) { installCalloutDefaults(t, "note", nil) }
	installWarning := func(t *testing.T) { installCalloutDefaults(t, "warning", nil) }
	withoutKind := func(tree *pmdoc.Node) { delete(tree.Children[0].Attrs.Block, "kind") }
	steps := []struct {
		name string
		open func(t *testing.T, service *Service, id string, version int)
		held func(t *testing.T, service *Service, id string, asked, version int) bool
	}{
		{"a standing approval", func(t *testing.T, service *Service, id string, version int) {
			approveStoredVersion(t, service.store, id, version, "alice")
		}, func(t *testing.T, service *Service, id string, _, version int) bool {
			return reviewsOfVersion(t, service, id, version) > 0
		}},
		{"an open approval request", func(t *testing.T, service *Service, id string, version int) {
			openStoredApprovalAsk(t, service.store, id, version)
		}, func(t *testing.T, service *Service, id string, asked, version int) bool {
			moved, requested := requestedVersions(t, service)
			if moved != version || requested != asked && requested != version {
				t.Fatalf("the request names version %d, requested at %d, want version %d, requested at %d or at it", moved, requested, version, asked)
			}
			return requested == version
		}},
	}
	for _, row := range []struct {
		name, opens       string
		edit              func(tree *pmdoc.Node)
		flag              func(ask pmdoc.AskView)
		stage, then, step func(t *testing.T)
		between           func(t *testing.T)
		says              string
		holds             bool
		holdsRequest      bool
	}{
		{name: "an install between its render and its approval moves the kind", opens: `kind="warning"`, edit: withoutKind, stage: installNote, then: installWarning, says: ` kind="note"`},
		{name: "an install while its approval is judged moves the kind", opens: `kind="warning"`, edit: withoutKind, stage: installNote, between: installWarning, says: ` kind="note"`},
		{name: "its text says the approved kind", opens: `kind="warning"`, stage: installNote, says: ` kind="warning"`, holds: true},
		{name: "its text says a language that a parse cuts", opens: `kind="warning"`, edit: func(tree *pmdoc.Node) {
			tree.Children[1].Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some("go extra")}
		}, stage: installNote, says: "```go extra\n"},
		{name: "an install during the step brings the approved spelling back", opens: `kind="note"`, edit: withoutKind, step: installNote, says: ":::callout{#c1}\n", holds: true},
		{name: "its tree flags the question", opens: `kind="warning"`, flag: func(ask pmdoc.AskView) { ask.SetInvalid("the question has no text") }, step: installNote, says: ` kind="warning"`, holdsRequest: true},
		{name: "an install during the step withdraws an attribute that it holds", opens: `kind="note" title="Draft"`, edit: withoutKind,
			step: func(t *testing.T) { installCalloutWithoutTitle(t, "note") }, says: ":::callout{#c1 title=\"Draft\"}\n"},
		{name: "an install during the step withdraws an attribute of the approved text", opens: `kind="warning" title="Draft"`,
			step: func(t *testing.T) { installCalloutWithoutTitle(t, nil) }, says: ` title="Draft"`, holds: true},
	} {
		for _, step := range steps {
			t.Run(row.name+"/"+step.name, func(t *testing.T) {
				pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
				service, id := newResidentReadService(t, ":::callout{#c1 "+row.opens+"}\nInside the callout.\n:::\n\n```go\nrun()\n```\n\n"+
					":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
				service.SetFormGate(formKept)
				settleNow(service, id)
				storeEarlierReleasesVersion(t, service, id)
				asked, approved := newestVersion(t, service, id)
				if !strings.Contains(approved, " "+row.opens+"}") || !strings.Contains(approved, ` state="open"`) {
					t.Fatalf("version %d holds %q, want the callout's attributes and the question's state", asked, approved)
				}
				step.open(t, service, id, asked)
				editAsBrowserPeer(t, service, id, 1, reuseBob, func(tree *pmdoc.Node) *pmdoc.Node {
					delete(tree.Children[2].Attrs.Block, "state")
					if row.edit != nil {
						row.edit(tree)
					}
					return tree
				})
				waitForLandedAppends(t, service, id)
				if row.stage != nil {
					installAtSchemaCheck(t, service, 1, func() { row.stage(t) })
				}
				through := func(tx pgx.Tx) pgx.Tx { return tx }
				if row.between != nil {
					through = installAtRead(t, asked, func() { row.between(t) })
				}
				if err := joinedCommitThrough(t, service, through, func(ctx context.Context, tx pgx.Tx) error {
					rendered, err := renderedLive(ctx, t, tx, service, id)
					if err != nil {
						return err
					}
					if row.flag != nil {
						row.flag(pmdoc.AskOf(rendered.tree.Children[2]))
					}
					made, err := service.stageVersion(ctx, id, rendered, nil)
					if err != nil {
						return err
					}
					if row.step != nil {
						installAtSchemaCheck(t, service, 1, func() { row.step(t) })
					}
					if row.then != nil {
						row.then(t)
					}
					_, err = service.writeVersionTx(ctx, tx, id, made.rendered, reuseBob, &versionWrite{
						authors: []model.Actor{reuseBob}, settlement: true, staged: &made,
					})
					return err
				}); err != nil {
					t.Fatalf("store the version: %v", err)
				}
				version, stored := newestVersion(t, service, id)
				if version != asked+1 || !strings.Contains(stored, row.says) || strings.Contains(stored, ` state="open"`) {
					t.Fatalf("version %d holds %q, want version %d with %q and without the question's state", version, stored, asked+1, row.says)
				}
				want := row.holds || row.holdsRequest && step.name == "an open approval request"
				if held := step.held(t, service, id, asked, version); held != want {
					t.Errorf("version %d holds what version %d was given: %t, want %t", version, asked, held, want)
				}
			})
		}
	}
}

type installingTx struct {
	pgx.Tx
	version int
	install *sync.Once
	run     func()
}

func (tx *installingTx) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *installingTx) QueryRow(ctx context.Context, statement string, args ...any) pgx.Row {
	if strings.Contains(statement, "v.artifact_id = $1::uuid and v.number = $2") && args[1] == tx.version {
		tx.install.Do(tx.run)
	}
	return tx.Tx.QueryRow(ctx, statement, args...)
}

func installAtRead(t *testing.T, version int, install func()) func(tx pgx.Tx) pgx.Tx {
	t.Helper()
	installed := false
	testcleanup.Add(t, func() {
		if !installed {
			t.Errorf("the write read no whole text of version %d, want the install at that read", version)
		}
	})
	return func(tx pgx.Tx) pgx.Tx {
		return &installingTx{Tx: tx, version: version, install: new(sync.Once), run: func() { installed = true; install() }}
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionWithNoTreeIsJudgedForItsApprovalByItsTextUnderTheServedSchema(t *testing.T) {
	for _, row := range []struct {
		name  string
		carry func(ctx context.Context, tx pgx.Tx, service *Service, id string, number int, markdown string) error
	}{
		{"an upload", func(ctx context.Context, tx pgx.Tx, service *Service, id string, number int, markdown string) error {
			return CarryUploadedApproval(ctx, tx, service.events, formKept, id, model.Version{Number: number}, markdown, nil)
		}},
		{"the newest version of a reopened issue's document", func(ctx context.Context, tx pgx.Tx, service *Service, id string, number int, markdown string) error {
			return service.followVersion(ctx, tx, ClosedIssueVersion{
				artifactID: id, version: model.Version{Number: number}, stored: versions.Stored{Number: number, Text: markdown}, mover: reuseBob,
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, calloutDefaults(t, nil, nil))
			service, id := newResidentReadService(t, ":::callout{#c1}\nInside the callout.\n:::\n\n"+
				":::ask{#ttl urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
			service.SetFormGate(formKept)
			settleNow(service, id)
			storeEarlierReleasesVersion(t, service, id)
			if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1`, id); err != nil {
				t.Fatalf("store the version as a release without render stamps did: %v", err)
			}
			asked, approved := newestVersion(t, service, id)
			markdown := strings.Replace(approved, ` state="open"`, "", 1)
			if markdown == approved || !strings.Contains(approved, ":::callout{#c1}\n") {
				t.Fatalf("version %d holds %q, want the question's state and a callout without a kind", asked, approved)
			}
			approveStoredVersion(t, service.store, id, asked, "alice")
			installCalloutDefaults(t, "note", nil)
			installAtSchemaCheck(t, service, 1, func() { installCalloutDefaults(t, "warning", nil) })
			if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				insertStoredVersion(ctx, t, tx, id, asked+1, markdown)
				return row.carry(ctx, tx, service, id, asked+1, markdown)
			}); err != nil {
				t.Fatalf("carry the approval: %v", err)
			}
			if reviewsOfVersion(t, service, id, asked+1) != 1 {
				t.Errorf("version %d has no approval, want the approval of version %d, whose text it holds but for the question's state", asked+1, asked)
			}
		})
	}
}

func reviewsOfVersion(t *testing.T, service *Service, id string, version int) int {
	t.Helper()
	var reviews int
	if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from artifact_reviews where artifact_id = $1 and version = $2`, id, version).Scan(&reviews); err != nil {
		t.Fatalf("count the reviews of version %d: %v", version, err)
	}
	return reviews
}

func requestedVersions(t *testing.T, service *Service) (version, requested int) {
	t.Helper()
	if err := service.store.Pool.QueryRow(t.Context(), `
		select (approval -> 'documents' -> 0 ->> 'version')::int, (approval -> 'documents' -> 0 ->> 'requested_version')::int
		from asks where kind = 'approval' and state = 'open'
	`).Scan(&version, &requested); err != nil {
		t.Fatalf("read the approval request: %v", err)
	}
	return version, requested
}
