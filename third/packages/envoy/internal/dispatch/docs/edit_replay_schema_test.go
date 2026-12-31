//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const schemaInstallDocument = "First paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n\nSecond paragraph.\n"

type schemaInstallHolds struct {
	lateLoad, lateBuild func(t *testing.T, run *replayRun)
	totals              func(t *testing.T, run *replayRun, artifactID string, staged pmdoc.BlockSchema) (commit func(ctx context.Context) error, after func(met *pmdoc.Node))
}

var schemaInstallHeld *schemaInstallHolds

func runSchemaInstallReplay(t *testing.T, run *replayRun) {
	t.Run("transaction", func(t *testing.T) { schemaInstallTransactionRow(t, run) })
	t.Run("no-text", func(t *testing.T) { schemaInstallNoTextRow(t, run) })
	t.Run("totals", func(t *testing.T) { schemaInstallTotalsRow(t, run) })
	t.Run("install-gap", func(t *testing.T) { schemaInstallGapRow(t, run, schemaInstallHeld != nil) })
	lateLoad, lateBuild := schemaInstallLateLoadRow, schemaInstallLateBuildRow
	if schemaInstallHeld != nil {
		lateLoad, lateBuild = schemaInstallHeld.lateLoad, schemaInstallHeld.lateBuild
	}
	t.Run("late-load", func(t *testing.T) { lateLoad(t, run) })
	t.Run("late-build", func(t *testing.T) { lateBuild(t, run) })
}

func runSchemaInstallExtraReplay(t *testing.T, run *replayRun) {
	t.Run("respelled-no-text", func(t *testing.T) { schemaInstallRespelledNoTextRow(t, run) })
	t.Run("rendered-attribute", func(t *testing.T) { schemaInstallRenderedAttributeRow(t, run) })
}

func overlayBlockSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	return schema
}

func replaySizeSchema(t *testing.T, creatable bool) pmdoc.BlockSchema {
	t.Helper()
	schema := overlayBlockSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name != "size" {
				continue
			}
			attribute.CreatableSince = attribute.Since
			if !creatable {
				attribute.CreatableSince = schema.Version + 1
			}
			return schema
		}
	}
	t.Fatal("the served schema declares no plan_task size attribute")
	return schema
}

func replayStagedTypeSchema(t *testing.T, typeName string) pmdoc.BlockSchema {
	t.Helper()
	schema := overlayBlockSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name == typeName {
			schema.Types[index].CreatableSince = schema.Version + 1
			return schema
		}
	}
	t.Fatalf("the served schema declares no %s type", typeName)
	return schema
}

func installAsTheInstaller(t *testing.T, service *Service, schema pmdoc.BlockSchema) func() {
	t.Helper()
	before := string(pmdoc.SchemaJSON())
	if err := pmdoc.Install(schema); err != nil {
		t.Fatalf("install the schema: %v", err)
	}
	if string(pmdoc.SchemaJSON()) == before {
		return nil
	}
	return func() { service.CloseDocumentSockets() }
}

func replayInstallNow(t *testing.T, service *Service, schema pmdoc.BlockSchema) {
	t.Helper()
	if hook := installAsTheInstaller(t, service, schema); hook != nil {
		hook()
	}
}

func requireRespelled(t *testing.T, tree *pmdoc.Node, before string) {
	t.Helper()
	after, err := documentMarkdown(tree)
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatalf("the install leaves the document spelled %q; the row needs an install that respells it", before)
	}
}

func schemaInstallDocumentOf(t *testing.T, run *replayRun, name, markdown string) (string, *pmdoc.Node) {
	t.Helper()
	shape := replayShape{name: "schema install " + name, markdown: markdown}
	seed, err := shape.seed()
	if err != nil {
		t.Fatal(err)
	}
	artifactID := run.document(t, shape, seed)
	if err := run.service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room of %s: %v", name, err)
	}
	return artifactID, seed
}

func schemaInstallVersion(t *testing.T, run *replayRun, artifactID, row, edit string, before int, editErr error, want string) {
	t.Helper()
	number := run.versionNumber(t, artifactID)
	markdown, _ := run.versionRow(t, artifactID, number)
	if editErr != nil {
		t.Errorf("%s: %s answered %v, want it taken", row, edit, editErr)
	}
	if number != before+1 || markdown != want {
		t.Errorf("%s: %s stored version %d\n  %q\nwant version %d, the whole render under the served schema\n  %q", row, edit, number, markdown, before+1, want)
	}
	var install string
	switch row {
	case "transaction":
		install = "plan_task.size is proved uncreatable (30 to 30m), restored creatable (30m to 30), then made uncreatable between operations"
	case "install-gap", "late-load":
		install = "plan_task.size becomes uncreatable, respelling 30 as 30m"
	case "late-build":
		install = "plan_task.size becomes uncreatable (30 to 30m), then creatable (30m to 30)"
	case "totals":
		install = "plan_task becomes uncreatable while a sibling already has that type"
	default:
		t.Fatalf("no install change named for schema row %q", row)
	}
	run.write(t, replayRow{Shape: "schema install", Edit: row + ": install " + install + "; " + edit, Room: "warm", Error: errorText(editErr), VersionMade: number > before, VersionMarkdown: markdown})
}

func schemaInstallEdit(t *testing.T, run *replayRun, artifactID, row, edit string, ops ...model.EditOp) {
	t.Helper()
	before := run.versionNumber(t, artifactID)
	met := liveTree(t, run.service, artifactID)
	_, err := editCostApply(run.service, artifactID, ops, nil)
	_, want, wantErr := editCostAnswerOf(t, met, ops...)
	if wantErr != nil {
		t.Fatalf("%s: the whole render of %s refused: %v", row, edit, wantErr)
	}
	schemaInstallVersion(t, run, artifactID, row, edit, before, err, want)
}

func schemaInstallReplace(find, with string) model.EditOp {
	return model.EditOp{Op: "replace", Find: find, With: with}
}

func schemaInstallTransactionRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, replaySizeSchema(t, true))
	artifactID, _ := schemaInstallDocumentOf(t, run, "transaction", schemaInstallDocument)
	met := liveTree(t, run.service, artifactID)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	replayInstallNow(t, run.service, replaySizeSchema(t, false))
	requireRespelled(t, met, spelled)
	respelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	replayInstallNow(t, run.service, replaySizeSchema(t, true))
	requireRespelled(t, met, respelled)
	before := run.versionNumber(t, artifactID)
	first, second := schemaInstallReplace("First paragraph.", "First paragraph changed."), schemaInstallReplace("Second paragraph.", "Second paragraph changed.")
	err = joinedWrite(run.service, func(ctx context.Context) error {
		if _, err := run.service.ApplyOps(ctx, artifactID, []model.EditOp{first}, editCostActor, nil); err != nil {
			return err
		}
		replayInstallNow(t, run.service, replaySizeSchema(t, false))
		if _, err := run.service.ApplyOps(ctx, artifactID, []model.EditOp{second}, editCostActor, nil); err != nil {
			return err
		}
		_, err := run.service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	})
	_, want, wantErr := editCostAnswerOf(t, met, first, second)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	schemaInstallVersion(t, run, artifactID, "transaction", "the operations on each side of the install", before, err, want)
	schemaInstallEdit(t, run, artifactID, "transaction", "the edit after the transaction", schemaInstallReplace("First paragraph changed.", "First paragraph changed again."))
}

func schemaInstallNoTextRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, overlayBlockSchema(t))
	const stored = "Title\n=====\n\nAlpha paragraph.\n"
	artifactID, seed := schemaInstallDocumentOf(t, run, "no text", "# Title\n\nAlpha paragraph.\n")
	written, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	reread, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatal(err)
	}
	if respelled, err := documentMarkdown(reread); err != nil || respelled != written || written == stored {
		t.Fatalf("the stored spelling %q renders as %q, %v; want the renderer's other spelling %q", stored, respelled, err, written)
	}
	if _, err := run.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, renderer_version = $3,
			doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
		where artifact_id = $1
	`, artifactID, stored, pmdoc.RendererVersion); err != nil {
		t.Fatalf("store the version in the other spelling: %v", err)
	}
	before := run.versionNumber(t, artifactID)
	var updateBefore int64
	if err := run.database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&updateBefore); err != nil {
		t.Fatalf("read the cursor before the browser commit: %v", err)
	}
	replayInstallNow(t, run.service, replayStagedTypeSchema(t, "decision"))
	if respelled, err := documentMarkdown(seed); err != nil || respelled != written {
		t.Fatalf("the install respelled the document as %q, %v; the row needs one that leaves %q", respelled, err, written)
	}
	schemaInstallPeerCommit(t, run.service, artifactID, 1, func(txn *crdt.Transaction, element *crdt.YXmlElement) bool {
		if len(element.Children()) == 0 {
			return false
		}
		text, ok := element.Children()[0].(*crdt.YXmlText)
		if !ok {
			return false
		}
		text.Insert(txn, 0, "x", nil)
		text.Delete(txn, 0, 1)
		return true
	})
	settleCurrentGeneration(t, run.service, artifactID)
	var updateAfter int64
	var changed bool
	if err := run.database.Pool.QueryRow(context.Background(), `
		select version, content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
	`, artifactID).Scan(&updateAfter, &changed); err != nil {
		t.Fatalf("read the browser commit's stored row: %v", err)
	}
	if updateAfter <= updateBefore {
		t.Fatalf("the browser commit stored no new update: before %d, after %d", updateBefore, updateAfter)
	}
	if changed {
		t.Error("the browser commit that changes no text stored a content change, which credits its person")
	}
	number := run.versionNumber(t, artifactID)
	markdown, _ := run.versionRow(t, artifactID, number)
	if number != before {
		t.Errorf("a browser commit that changes no text and its settlement made version %d\n  %q\nwant none after version %d", number, markdown, before)
	}
	run.write(t, replayRow{Shape: "schema install", Edit: "no-text: install makes decision uncreatable and leaves the document's spelling unchanged; the browser commit and its settlement", Room: "warm", VersionMade: number > before, VersionMarkdown: markdown})
}

func schemaInstallRespelledNoTextRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, replaySizeSchema(t, true))
	artifactID, seed := schemaInstallDocumentOf(t, run, "respelled no text", schemaInstallDocument)
	spelled := schemaInstallRendererSpelling(t, run, artifactID, seed)
	before := run.versionNumber(t, artifactID)
	replayInstallNow(t, run.service, replaySizeSchema(t, false))
	requireRespelled(t, seed, spelled)
	schemaInstallPeerCommit(t, run.service, artifactID, 2, func(txn *crdt.Transaction, element *crdt.YXmlElement) bool {
		if len(element.Children()) == 0 {
			return false
		}
		text, ok := element.Children()[0].(*crdt.YXmlText)
		if !ok {
			return false
		}
		text.Insert(txn, 0, "x", nil)
		text.Delete(txn, 0, 1)
		return true
	})
	settleCurrentGeneration(t, run.service, artifactID)
	var changed bool
	if err := run.database.Pool.QueryRow(context.Background(), `
		select content_changed from doc_updates where artifact_id = $1 order by version desc limit 1
	`, artifactID).Scan(&changed); err != nil {
		t.Fatalf("read the browser commit's stored row: %v", err)
	}
	if changed {
		t.Error("the browser commit that changes no text stored a content change, which credits its person")
	}
	number := run.versionNumber(t, artifactID)
	markdown, _ := run.versionRow(t, artifactID, number)
	if number != before {
		t.Errorf("a browser commit that changes no text, after an install that respells a block it does not touch, and its settlement made version %d\n  %q\nwant none after version %d", number, markdown, before)
	}
	run.write(t, replayRow{Shape: "schema install", Edit: "respelled-no-text (c-same-answers does not name this row): install makes plan_task.size uncreatable, respelling 30 as 30m; the browser commit and its settlement", Room: "warm", VersionMade: number > before, VersionMarkdown: markdown})
}

func schemaInstallRenderedAttributeRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, ownerRenderedSchema(t, false))
	artifactID, seed := schemaInstallDocumentOf(t, run, "rendered attribute", "First paragraph.\n\n:::plan_task{#task}\nWork.\n:::\n\nSecond paragraph.\n")
	schemaInstallRendererSpelling(t, run, artifactID, seed)
	before := run.versionNumber(t, artifactID)
	replayInstallNow(t, run.service, ownerRenderedSchema(t, true))
	schemaInstallPeerCommit(t, run.service, artifactID, 1, func(txn *crdt.Transaction, element *crdt.YXmlElement) bool {
		element.SetAttribute(txn, "owner", "bob")
		return true
	})
	settleCurrentGeneration(t, run.service, artifactID)
	number := run.versionNumber(t, artifactID)
	markdown, _ := run.versionRow(t, artifactID, number)
	if number != before+1 || !strings.Contains(markdown, `owner="bob"`) {
		t.Errorf("a browser commit that sets an attribute the installed schema renders and the schema before it did not, and its settlement, stored version %d\n  %q\nwant version %d holding the attribute", number, markdown, before+1)
	}
	run.write(t, replayRow{Shape: "schema install", Edit: "rendered-attribute (c-same-answers does not name this row): install makes plan_task.owner render in markdown; the browser commit and its settlement", Room: "warm", VersionMade: number > before, VersionMarkdown: markdown})
}

func ownerRenderedSchema(t *testing.T, rendered bool) pmdoc.BlockSchema {
	t.Helper()
	schema := overlayBlockSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name != "plan_task" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if attribute := &schema.Types[index].Attributes[attr]; attribute.Name == "owner" {
				attribute.CreatableSince = attribute.Since
				attribute.Markdown = &rendered
				return schema
			}
		}
	}
	t.Fatal("the served schema declares no plan_task owner attribute")
	return schema
}

func schemaInstallRendererSpelling(t *testing.T, run *replayRun, artifactID string, seed *pmdoc.Node) string {
	t.Helper()
	spelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, renderer_version = $3,
			doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
		where artifact_id = $1
	`, artifactID, spelled, pmdoc.RendererVersion); err != nil {
		t.Fatalf("store the version in the renderer's spelling: %v", err)
	}
	return spelled
}

func schemaInstallPeerCommit(t *testing.T, service *Service, artifactID string, index int, change func(*crdt.Transaction, *crdt.YXmlElement) bool) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the peer from the room: %v", err)
	}
	synced := peer.StateVector()
	changed := false
	peer.Transact(func(txn *crdt.Transaction) {
		children := txn.GetXmlFragment(fragmentName).Children()
		if index >= len(children) {
			return
		}
		if element, ok := children[index].(*crdt.YXmlElement); ok {
			changed = change(txn, element)
		}
	})
	if !changed {
		t.Fatalf("block %d of the room holds nothing the commit changes", index)
	}
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the peer's commit to the room: %v", err)
	}
}

func schemaInstallTotalsRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, overlayBlockSchema(t))
	artifactID, seed := schemaInstallDocumentOf(t, run, "totals", "Intro paragraph.\n\nTarget paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	first := schemaInstallReplace("Intro paragraph.", "Intro paragraph changed.")
	staged := replayStagedTypeSchema(t, "plan_task")
	commit := func(ctx context.Context) error {
		replayInstallNow(t, run.service, staged)
		_, err := run.service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}
	var after func(met *pmdoc.Node)
	if schemaInstallHeld != nil && schemaInstallHeld.totals != nil {
		commit, after = schemaInstallHeld.totals(t, run, artifactID, staged)
	}
	before := run.versionNumber(t, artifactID)
	err := joinedWrite(run.service, func(ctx context.Context) error {
		if _, err := run.service.ApplyOps(ctx, artifactID, []model.EditOp{first}, editCostActor, nil); err != nil {
			return err
		}
		return commit(ctx)
	})
	met, want, wantErr := editCostAnswerOf(t, seed, first)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	schemaInstallVersion(t, run, artifactID, "totals", "the write across the install", before, err, want)
	if after != nil {
		after(met)
	}
	closeDocumentRoom(t, run.service, artifactID)
	retype := model.EditOp{Op: "retype", Block: met.Children[1].ID(), Type: "plan_task"}
	before = run.versionNumber(t, artifactID)
	_, err = editCostApply(run.service, artifactID, []model.EditOp{retype}, nil)
	_, wantMarkdown, wantErr := editCostAnswerOf(t, met, retype)
	number := run.versionNumber(t, artifactID)
	markdown, _ := run.versionRow(t, artifactID, number)
	switch {
	case (err == nil) != (wantErr == nil):
		t.Errorf("the cold retype answered %v; the whole path answers %v", err, wantErr)
	case wantErr == nil && markdown != wantMarkdown:
		t.Errorf("the cold retype stored %q; the whole path stores %q", markdown, wantMarkdown)
	case wantErr != nil && number != before:
		t.Errorf("the refused cold retype made version %d after %d", number, before)
	}
	run.write(t, replayRow{Shape: "schema install", Edit: "totals: install makes plan_task uncreatable while a sibling already has that type; the cold retype", Room: "cold", Error: errorText(err), VersionMade: number > before, VersionMarkdown: markdown})
}

func schemaInstallGapRow(t *testing.T, run *replayRun, hold bool) {
	pmdoctest.UseBlockSchema(t, replaySizeSchema(t, true))
	artifactID, _ := schemaInstallDocumentOf(t, run, "install gap", schemaInstallDocument)
	met := liveTree(t, run.service, artifactID)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	hook := installAsTheInstaller(t, run.service, replaySizeSchema(t, false))
	requireRespelled(t, met, spelled)
	if !hold {
		hook()
	}
	schemaInstallEdit(t, run, artifactID, "install-gap", "the first edit", schemaInstallReplace("First paragraph.", "First paragraph changed."))
	if hold {
		hook()
	}
	schemaInstallEdit(t, run, artifactID, "install-gap", "the second edit", schemaInstallReplace("Second paragraph.", "Second paragraph changed."))
}

func schemaInstallLateLoadRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, replaySizeSchema(t, true))
	artifactID, seed := schemaInstallDocumentOf(t, run, "late load", schemaInstallDocument)
	spelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	closeDocumentRoom(t, run.service, artifactID)
	if err := run.service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	replayInstallNow(t, run.service, replaySizeSchema(t, false))
	requireRespelled(t, seed, spelled)
	schemaInstallEdit(t, run, artifactID, "late-load", "the edit after the load", schemaInstallReplace("First paragraph.", "First paragraph changed."))
}

func schemaInstallLateBuildRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, replaySizeSchema(t, true))
	artifactID, seed := schemaInstallDocumentOf(t, run, "late build", schemaInstallDocument)
	spelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	replayInstallNow(t, run.service, replaySizeSchema(t, false))
	requireRespelled(t, seed, spelled)
	respelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.service.Blocks(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	replayInstallNow(t, run.service, replaySizeSchema(t, true))
	requireRespelled(t, seed, respelled)
	schemaInstallEdit(t, run, artifactID, "late-build", "the edit after the build", schemaInstallReplace("First paragraph.", "First paragraph changed."))
}
