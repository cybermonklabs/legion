//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

const schemaInstallReplayDocument = "First paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n\nSecond paragraph.\n"

var schemaInstallReplayActor = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func stagedTypeSchema(t *testing.T, typeName string) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name == typeName {
			schema.Types[index].CreatableSince = schema.Version + 1
			return schema
		}
	}
	t.Fatalf("the served schema declares no %s type", typeName)
	return schema
}

func schemaInstallReplayRoom(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	service, id := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, id, markdown)
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	return service, id
}

func newestVersion(t *testing.T, service *Service, id string) (int, string) {
	t.Helper()
	var number int
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, id).Scan(&number, &markdown); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	return number, markdown
}

func wholeRenderOf(t *testing.T, tree *pmdoc.Node, ops ...model.EditOp) (*pmdoc.Node, string, error) {
	t.Helper()
	for _, op := range ops {
		out, err := applyAlone(tree, op)
		if err != nil {
			return nil, "", err
		}
		tree = out
	}
	markdown, err := documentMarkdown(tree)
	return tree, markdown, err
}

func editAndName(service *Service, id string, ops ...model.EditOp) error {
	return joinedWrite(service, func(ctx context.Context) error {
		outcome, err := service.ApplyOps(ctx, id, ops, schemaInstallReplayActor, nil)
		if err != nil || !outcome.Changed {
			return err
		}
		_, err = service.SnapshotVersion(ctx, id, schemaInstallReplayActor)
		return err
	})
}

func requireBasesVersion(t *testing.T, service *Service, id, what string, before int, err error, want string) int {
	t.Helper()
	if err != nil {
		t.Errorf("%s answered %v, want it taken", what, err)
	}
	number, markdown := newestVersion(t, service, id)
	if number != before+1 || markdown != want {
		t.Errorf("%s stored version %d\n  %q\nwant version %d, the whole render under the served schema\n  %q", what, number, markdown, before+1, want)
	}
	return number
}

// The replay's schema-install/transaction row: one joined write holds an agent operation before
// an install that respells a block the second operation does not touch, one after it, and the
// version the edits route names; another agent edit follows. Each stores the whole render, under
// the served schema, of the document the edits leave.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnInstallInsideAJoinedWriteStoresTheBasesVersion(t *testing.T) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	service, id := schemaInstallReplayRoom(t, schemaInstallReplayDocument)
	met := liveTree(t, service, id)
	spelled, err := documentMarkdown(met)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := newestVersion(t, service, id)
	first := model.EditOp{Op: "replace", Find: "First paragraph.", With: "First paragraph changed."}
	second := model.EditOp{Op: "replace", Find: "Second paragraph.", With: "Second paragraph changed."}
	err = joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{first}, schemaInstallReplayActor, nil); err != nil {
			return err
		}
		installNow(t, service, sizeSchema(t, false))
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{second}, schemaInstallReplayActor, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, id, schemaInstallReplayActor)
		return err
	})
	if respelled, renderErr := documentMarkdown(met); renderErr != nil || respelled == spelled {
		t.Fatalf("the install leaves the document spelled %q (%v); the row needs an install that respells it", spelled, renderErr)
	}
	_, want, wantErr := wholeRenderOf(t, met, first, second)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	before = requireBasesVersion(t, service, id, "the operations on each side of the install", before, err, want)
	third := model.EditOp{Op: "replace", Find: "First paragraph changed.", With: "First paragraph changed again."}
	met = liveTree(t, service, id)
	err = editAndName(service, id, third)
	_, want, wantErr = wholeRenderOf(t, met, third)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	requireBasesVersion(t, service, id, "the edit after the transaction", before, err, want)
}

// The replay's schema-install/totals row: a joined write edits one block, an install makes a type
// another block holds creatable only from the next version, and the write names its version; a
// cold agent edit then retypes a third block to that type. The write stores the whole render under
// the installed schema, and the retype is refused or stored as that schema decides.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWriteAcrossAStagingInstallAndAColdRetypeStoreTheBasesText(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, id := schemaInstallReplayRoom(t, "Intro paragraph.\n\nTarget paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	seed := liveTree(t, service, id)
	first := model.EditOp{Op: "replace", Find: "Intro paragraph.", With: "Intro paragraph changed."}
	staged := stagedTypeSchema(t, "plan_task")
	before, _ := newestVersion(t, service, id)
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{first}, schemaInstallReplayActor, nil); err != nil {
			return err
		}
		installNow(t, service, staged)
		_, err := service.SnapshotVersion(ctx, id, schemaInstallReplayActor)
		return err
	})
	met, want, wantErr := wholeRenderOf(t, seed, first)
	if wantErr != nil {
		t.Fatal(wantErr)
	}
	before = requireBasesVersion(t, service, id, "the write across the install", before, err, want)
	closeDocumentRoom(t, service, id)
	retype := model.EditOp{Op: "retype", Block: met.Children[1].ID(), Type: "plan_task"}
	err = editAndName(service, id, retype)
	_, wantMarkdown, wantErr := wholeRenderOf(t, met, retype)
	number, markdown := newestVersion(t, service, id)
	switch {
	case (err == nil) != (wantErr == nil):
		t.Errorf("the cold retype answered %v; the whole path answers %v", err, wantErr)
	case wantErr == nil && markdown != wantMarkdown:
		t.Errorf("the cold retype stored %q; the whole path stores %q", markdown, wantMarkdown)
	case wantErr != nil && number != before:
		t.Errorf("the refused cold retype made version %d after %d", number, before)
	}
}
