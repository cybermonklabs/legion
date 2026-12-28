//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAStoreSchemaAboveTheBuildInstallsItsOwnVersionAndClosesTheDocumentSockets(t *testing.T) {
	ctx := context.Background()
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	built := pmdoc.BuiltSchemaVersion()

	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's schema at boot: %v", err)
	}
	if pmdoc.SchemaVersion() != built {
		t.Fatalf("after the boot's read the process serves version %d, want this build's %d", pmdoc.SchemaVersion(), built)
	}
	open := admitSocket(t, server.URL, artifactID, "a socket opened on the schema this build serves")

	wake := make(chan struct{}, 1)
	installing, stopInstalling := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&schemanodes.Installer{
			Store:    database.Pool,
			Wake:     wake,
			OnSwitch: func() { service.CloseDocumentSockets() },
		}).Run(installing)
	}()
	testcleanup.Add(t, func() {
		stopInstalling()
		<-stopped
	})

	moveStoreAboveTheBuild(t, database, built)
	wake <- struct{}{}

	requireClosedForTheSchema(t, open, "the socket opened before the store moved above this build")
	if pmdoc.SchemaVersion() != built {
		t.Errorf("with the store at version %d the installed schema is version %d, want this build's own %d", built+1, pmdoc.SchemaVersion(), built)
	}
	if !pmdoc.IsTypedBlock("claim") {
		t.Errorf("with the store at version %d the claim type, read from version 1, is not installed", built+1)
	}
	if pmdoc.IsTypedBlock("future") {
		t.Errorf("with the store at version %d the typed block future, which that version introduces, is installed by a build of version %d", built+1, built)
	}

	admitSocket(t, server.URL, artifactID, "a socket opened once the store is above this build")
}
