package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func reviewerSchema(t *testing.T, server bool) pmdoc.BlockSchema {
	t.Helper()
	schema := sizeSchema(t, server)
	for index := range schema.Types {
		if schema.Types[index].Name != "ask" {
			continue
		}
		schema.Types[index].Attributes = append(slices.Clone(schema.Types[index].Attributes), pmdoc.BlockAttribute{
			Name:                 "reviewer",
			BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeString, Server: server, Since: 1, CreatableSince: 1},
		})
		return schema
	}
	t.Fatal("the served schema declares no ask type")
	return schema
}

func installClientOwned(t *testing.T, service *Service, took pmdoc.SchemaContext, clientOwned pmdoc.BlockSchema) func() {
	t.Helper()
	hook := installAsTheInstaller(t, service, clientOwned)
	if !slices.Contains(took.ServerAttributesInMarkdown("ask"), "reviewer") ||
		slices.Contains(pmdoc.CurrentSchemaContext().ServerAttributesInMarkdown("ask"), "reviewer") {
		t.Error("the fixture's install leaves reviewer as the ask block's server attribute it was")
	}
	return hook
}

func forgeReviewer(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		loose := blockByID(tree, "loose")
		if loose == nil {
			t.Fatal("the document holds no ask block loose")
		}
		loose.Attrs.Block["reviewer"] = "mallory"
		return tree
	})
}

// A version takes its schema when its capture starts. An install that lands after that, before
// the capture strips the version's ask blocks, changes no byte of the version: the strip reads
// the schema the capture took, under which the version is rendered, so the ask block keeps no
// attribute that schema's server owns.
//
//nolint:paralleltest // Each row installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAVersionStripsUnderTheSchemaItsCaptureTook(t *testing.T) {
	edit := model.EditOp{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}
	for _, row := range []struct {
		name  string
		seam  func(service *Service) *func(room string)
		want  string
		write func(ctx context.Context, service *Service, artifactID string) error
	}{
		{
			name: "a version alone in its transaction",
			seam: func(service *Service) *func(string) { return &service.afterCaptureAuthorsTake },
			want: editCostAskDocument,
			write: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.NamedVersion(ctx, artifactID, "named", editCostActor)
				return err
			},
		},
		{
			name: "a version after its transaction's agent edit",
			seam: func(service *Service) *func(string) { return &service.afterCaptureFork },
			want: strings.Replace(editCostAskDocument, edit.Find, edit.With, 1),
			write: func(ctx context.Context, service *Service, artifactID string) error {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{edit}, editCostActor, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, artifactID, editCostActor)
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			serverOwned, clientOwned := reviewerSchema(t, true), reviewerSchema(t, false)
			pmdoctest.UseBlockSchema(t, serverOwned)
			service, artifactID := editCostRoom(t, editCostAskDocument)
			forgeReviewer(t, service, artifactID)
			before := latestVersionNumber(t, service, artifactID)
			var hook func()
			installed := false
			seam := row.seam(service)
			*seam = func(room string) {
				if room == artifactID && !installed {
					installed = true
					hook = installClientOwned(t, service, pmdoc.CurrentSchemaContext(), clientOwned)
				}
			}
			err := joinedWrite(service, func(ctx context.Context) error { return row.write(ctx, service, artifactID) })
			*seam = nil
			if hook != nil {
				hook()
			}
			if err != nil {
				t.Fatalf("write the version: %v", err)
			}
			if !installed {
				t.Fatal("the version passed no seam between its capture's schema and its strip")
			}
			number := latestVersionNumber(t, service, artifactID)
			markdown, _ := readPointVersion(t, service, artifactID, number)
			if number != before+1 || markdown != row.want {
				t.Errorf("the write stored version %d after %d:\n%s\nwant the document stripped under the schema its capture took:\n%s", number, before, markdown, row.want)
			}
		})
	}
	t.Run("a version holding a copied ask", func(t *testing.T) {
		served, unwaited := servedBlockSchema(t), servedBlockSchema(t)
		for index := range unwaited.Types {
			if unwaited.Types[index].Name == "ask" {
				unwaited.Types[index].WaitsOnPerson = false
			}
		}
		pmdoctest.UseBlockSchema(t, served)
		copied := editCostCopyWordingRows()[0]
		service, artifactID := editCostRoom(t, copied.document())
		seedEditCostCopySource(t, service, artifactID, copied.id, copied.change)
		tree := liveTree(t, service, artifactID)
		pinned := pmdoc.CurrentSchemaContext()
		if hook := installAsTheInstaller(t, service, unwaited); hook != nil {
			hook()
		}
		if pmdoc.CurrentSchemaContext().TypeWaitsOnPerson("ask") {
			t.Fatal("the install left the ask type waiting on a person")
		}
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		stripped, err := storableVersionTree(withSchemaContext(ctx, pinned), tx, artifactID, tree)
		if err != nil {
			t.Fatalf("strip the version under the pinned schema: %v", err)
		}
		block := blockByID(stripped, copied.id)
		if block == nil || block.Attrs.Block["state"] != "answered" || block.Attrs.Block["answered_by"] != "alice" {
			t.Errorf("the copied ask block holds %v after the strip, want the state and answerer a version keeps of a copy whose source it agrees with", block)
		}
	})
}

// An operation that pins a schema before it writes the versions of two documents keeps that
// schema for both, though an install lands in the first version's write: the second version is
// rendered, stripped and its totals keyed under the pinned schema, not the one installed since.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestTheVersionsOfAPinnedOperationKeepItsSchemaAcrossAnInstall(t *testing.T) {
	serverOwned, clientOwned := reviewerSchema(t, true), reviewerSchema(t, false)
	pmdoctest.UseBlockSchema(t, serverOwned)
	pinned := pmdoc.CurrentSchemaContext()
	const second = "Intro paragraph.\n\n:::plan_task{#task size=\"30\"}\nWork.\n:::\n\n" +
		":::ask{#loose urgency=\"low\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n"
	service, firstID := editCostRoom(t, "First document.\n")
	secondID := createIssueDocument(t, service.store, 2, "# Second")
	seedServiceText(t, service, secondID, second)
	forgeReviewer(t, service, secondID)
	before := latestVersionNumber(t, service, secondID)
	var hook func()
	installed := false
	install := func(room string) error {
		if room == firstID && !installed {
			installed = true
			hook = installClientOwned(t, service, pinned, clientOwned)
		}
		return nil
	}
	service.commitHooks.beforeVersionWrite.Store(&install)
	err := joinedWrite(service, func(ctx context.Context) error {
		ctx = withSchemaContext(ctx, pinned)
		if _, err := service.NamedVersion(ctx, firstID, "first", editCostActor); err != nil {
			return err
		}
		_, err := service.NamedVersion(ctx, secondID, "second", editCostActor)
		return err
	})
	service.commitHooks.beforeVersionWrite.Store(nil)
	if hook != nil {
		hook()
	}
	if err != nil {
		t.Fatalf("write the operation's versions: %v", err)
	}
	if !installed {
		t.Fatal("the first version's write ran no install")
	}
	number := latestVersionNumber(t, service, secondID)
	markdown, _ := readPointVersion(t, service, secondID, number)
	if number != before+1 || markdown != second {
		t.Errorf("the operation stored version %d of the second document after %d:\n%s\nwant it rendered and stripped under the schema the operation pinned:\n%s", number, before, markdown, second)
	}
	if _, stored, err := readStoredTotals(t.Context(), service.store.Pool, secondID, markdown, pinned); err != nil || !stored {
		t.Errorf("the second version stored no totals under the schema the operation pinned (%v)", err)
	}
	if _, stored, err := readStoredTotals(t.Context(), service.store.Pool, secondID, markdown, pmdoc.CurrentSchemaContext()); err != nil || stored {
		t.Errorf("the second version stored totals under the schema installed after the operation pinned its own (stored %t, %v)", stored, err)
	}
}

// An install that stops the ask type waiting on a person lands after an agent's delete of an open
// ask block took its schema. The edit counts the ask blocks it drops under the schema it took, so
// the delete is refused and the ask stays open.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnInstallInsideAnEditKeepsItsOpenAskRefusal(t *testing.T) {
	served, unwaited := servedBlockSchema(t), servedBlockSchema(t)
	for index := range unwaited.Types {
		if unwaited.Types[index].Name == "ask" {
			unwaited.Types[index].WaitsOnPerson = false
		}
	}
	pmdoctest.UseBlockSchema(t, served)
	service, artifactID, askID, _, _ := blockAskHarness(t)
	var hook func()
	installed := false
	service.afterForkAuthorsTake = func(room string) {
		if room == artifactID && !installed {
			installed = true
			hook = installAsTheInstaller(t, service, unwaited)
		}
	}
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: "decision"}}, editingSession, nil)
	service.afterForkAuthorsTake = nil
	if hook != nil {
		hook()
	}
	if !installed {
		t.Fatal("the edit made no fork read, so no install landed inside it")
	}
	if pmdoc.CurrentSchemaContext().TypeWaitsOnPerson("ask") {
		t.Fatal("the install left the ask type waiting on a person")
	}
	var invalidAsk *ErrInvalidAskBlock
	if !errors.As(err, &invalidAsk) || !strings.Contains(err.Error(), "decision") {
		t.Fatalf("the delete of the open ask block across the install = %v, want it refused for the block it drops", err)
	}
	if state, _ := askRowState(t, service, askID); state != "open" {
		t.Fatalf("the refused delete left the ask %q, want it open", state)
	}
}
