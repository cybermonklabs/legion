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

// A store a newer build migrated, above the version this build was made for, is installed at this
// build's own version, with the elements that version reads and nothing else, and the process
// keeps serving (c-schema-holder). The install moved what the process serves - the claim type the
// same migration brought, which this build reads - so the switch closes the document socket that
// was admitted on the schema before it, with the code a browser reads as "the schema moved", and
// the socket the browser opens again is admitted. The installer runs as cmd/dispatch's main runs
// it - read once at boot (schemanodes.InstallFromStore), then again on each wake by an Installer
// whose OnSwitch closes the document sockets (Service.CloseDocumentSockets) - over a real socket
// of this package's own server.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAStoreSchemaAboveTheBuildInstallsItsOwnVersionAndClosesTheDocumentSockets(t *testing.T) {
	ctx := context.Background()
	// The installed schema is the process's, not this test's: the hook puts back the schema
	// installed before the test once it is over, after the server's own cleanup has stopped it.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	built := pmdoc.BuiltSchemaVersion()

	// The boot's read, as the server makes it beside its migrations.
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's schema at boot: %v", err)
	}
	if pmdoc.SchemaVersion() != built {
		t.Fatalf("after the boot's read the process serves version %d, want this build's %d", pmdoc.SchemaVersion(), built)
	}
	open := admitSocket(t, server.URL, artifactID, "a socket opened on the schema this build serves")

	// The installer, wired as the server wires it.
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

	// The browser connects again, and the process admits it: a store above the build takes
	// nothing out of service.
	admitSocket(t, server.URL, artifactID, "a socket opened once the store is above this build")
}
