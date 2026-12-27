package docs

// The head's side of the schema-install replay's install-gap, late-rendering and totals rows
// (schema_install_replay_test.go). Each row holds the switch hook, a room load, a resident build
// or a version's write at a seam only the head has, so the rendering an edit meets, or the one a
// version stores totals of, was made under another schema than the one the process serves then,
// and holds each stored version to the whole render the base stores.

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	schemaInstallHeld = &schemaInstallHolds{lateLoad: heldSchemaInstallLateLoadRow, lateBuild: heldSchemaInstallLateBuildRow, totals: heldSchemaInstallTotals}
}

//nolint:paralleltest // Each row installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestASchemaInstallIsCheckedWhereTheRenderingIsUsed(t *testing.T) {
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	run := &replayRun{database: database, service: service}
	run.seedOwner(t)
	t.Run("install-gap", func(t *testing.T) { schemaInstallGapRow(t, run, true) })
	t.Run("late-load", func(t *testing.T) { heldSchemaInstallLateLoadRow(t, run) })
	t.Run("late-build", func(t *testing.T) { heldSchemaInstallLateBuildRow(t, run) })
}

// schemaInstallHold is a seam's hold of one document: the seam waits at it once, until release.
type schemaInstallHold struct {
	artifactID       string
	once             sync.Once
	reached, release chan struct{}
}

func newSchemaInstallHold(artifactID string) *schemaInstallHold {
	return &schemaInstallHold{artifactID: artifactID, reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *schemaInstallHold) at(room string) {
	if room != h.artifactID {
		return
	}
	h.once.Do(func() {
		close(h.reached)
		<-h.release
	})
}

// A room load that no socket drives takes its schema, is held after its last read of it while an
// install respells the document's minutes attribute, and publishes its rendering after the
// install's drop; an agent edit of another block follows.
func heldSchemaInstallLateLoadRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	artifactID, _ := schemaInstallDocumentOf(t, run, "late load", schemaInstallDocument)
	closeDocumentRoom(t, run.service, artifactID)
	hold := newSchemaInstallHold(artifactID)
	run.service.afterLoadDeletesRead = hold.at
	loaded := make(chan error, 1)
	go func() { loaded <- run.service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room load at its hold", hold.reached)
	installNow(t, run.service, sizeSchema(t, false))
	close(hold.release)
	if err := testwait.Receive(t, "the held room load", loaded); err != nil {
		t.Fatalf("the held room load: %v", err)
	}
	run.service.afterLoadDeletesRead = nil
	schemaInstallEdit(t, run, artifactID, "late-load", "the edit after the load", schemaInstallReplace("First paragraph.", "First paragraph changed."))
}

// An install respells the document; a read starts a resident build under that schema, held
// after its last read of it while a second install respells the attribute back with the switch
// hook held back; the build publishes, and an agent edit of another block runs before the hook.
func heldSchemaInstallLateBuildRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	artifactID, _ := schemaInstallDocumentOf(t, run, "late build", schemaInstallDocument)
	installNow(t, run.service, sizeSchema(t, false))
	hold := newSchemaInstallHold(artifactID)
	run.service.OnResidentBuildForTest(hold.at)
	defer run.service.OnResidentBuildForTest(nil)
	read := make(chan error, 1)
	go func() {
		_, err := run.service.Blocks(context.Background(), artifactID)
		read <- err
	}()
	testwait.Receive(t, "the resident build at its hold", hold.reached)
	hook := installAsTheInstaller(t, run.service, sizeSchema(t, true))
	close(hold.release)
	if err := testwait.Receive(t, "the held resident build", read); err != nil {
		t.Fatalf("the held resident build: %v", err)
	}
	schemaInstallEdit(t, run, artifactID, "late-build", "the edit after the build", schemaInstallReplace("First paragraph.", "First paragraph changed."))
	if hook != nil {
		hook()
	}
}

func heldSchemaInstallTotals(t *testing.T, run *replayRun, artifactID string, staged pmdoc.BlockSchema) (func(context.Context) error, func(*pmdoc.Node)) {
	var took pmdoc.SchemaContext
	var hook func()
	installed := false
	install := func(room string) error {
		if room == artifactID && !installed {
			installed, took = true, pmdoc.CurrentSchemaContext()
			hook = installAsTheInstaller(t, run.service, staged)
		}
		return nil
	}
	commit := func(ctx context.Context) error {
		run.service.commitHooks.beforeVersionWrite.Store(&install)
		defer run.service.commitHooks.beforeVersionWrite.Store(nil)
		_, err := run.service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}
	after := func(met *pmdoc.Node) {
		if !installed {
			t.Fatal("totals: the version's write ran no install once it had taken its schema")
		}
		if hook != nil {
			hook()
		}
		markdown, _ := run.versionRow(t, artifactID, run.versionNumber(t, artifactID))
		_, want := totalsContextReference(t, took, met)
		got, stored, err := readStoredTotals(t.Context(), run.database.Pool, artifactID, markdown, took)
		if err != nil {
			t.Fatal(err)
		}
		if !stored || !reflect.DeepEqual(got, want) {
			t.Errorf("totals: the write stored under the schema its version took %+v (stored %t), want the totals that schema measures %+v", got, stored, want)
		}
		if _, other, err := readStoredTotals(t.Context(), run.database.Pool, artifactID, markdown, pmdoc.CurrentSchemaContext()); err != nil || other {
			t.Errorf("totals: the write stored totals under the schema installed after its version took its own (stored %t, %v)", other, err)
		}
	}
	return commit, after
}
