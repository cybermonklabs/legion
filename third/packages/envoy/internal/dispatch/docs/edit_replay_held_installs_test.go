//go:build testhooks

package docs

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	schemaInstallHeld = &schemaInstallHolds{lateLoad: heldSchemaInstallLateLoadRow, lateBuild: heldSchemaInstallLateBuildRow}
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

func heldSchemaInstallLateLoadRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	artifactID, seed := schemaInstallDocumentOf(t, run, "late load", schemaInstallDocument)
	spelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	closeDocumentRoom(t, run.service, artifactID)
	hold := newSchemaInstallHold(artifactID)
	run.service.afterLoadDeletesRead = hold.at
	loaded := make(chan error, 1)
	go func() { loaded <- run.service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room load at its hold", hold.reached)
	installNow(t, run.service, sizeSchema(t, false))
	requireRespelled(t, seed, spelled)
	close(hold.release)
	if err := testwait.Receive(t, "the held room load", loaded); err != nil {
		t.Fatalf("the held room load: %v", err)
	}
	run.service.afterLoadDeletesRead = nil
	schemaInstallEdit(t, run, artifactID, "late-load", "the edit after the load", schemaInstallReplace("First paragraph.", "First paragraph changed."))
}

func heldSchemaInstallLateBuildRow(t *testing.T, run *replayRun) {
	pmdoctest.UseBlockSchema(t, sizeSchema(t, true))
	artifactID, seed := schemaInstallDocumentOf(t, run, "late build", schemaInstallDocument)
	spelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
	installNow(t, run.service, sizeSchema(t, false))
	requireRespelled(t, seed, spelled)
	respelled, err := documentMarkdown(seed)
	if err != nil {
		t.Fatal(err)
	}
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
	requireRespelled(t, seed, respelled)
	close(hold.release)
	if err := testwait.Receive(t, "the held resident build", read); err != nil {
		t.Fatalf("the held resident build: %v", err)
	}
	schemaInstallEdit(t, run, artifactID, "late-build", "the edit after the build", schemaInstallReplace("First paragraph.", "First paragraph changed."))
	if hook != nil {
		hook()
	}
}
