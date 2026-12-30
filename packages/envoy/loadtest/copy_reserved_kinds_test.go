package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	reservedKindsTestEnv = "LOADTEST_TEST_COPIES_RESERVED_KINDS"
	reservedKindsCopyEnv = "LOADTEST_TEST_RESERVED_KINDS_COPY"
	reservedKindsCopied  = "the copy of a source with author-only issues or documents returned without an error"
)

type reservedKindsCopy struct {
	Database        string
	Multiple        int
	PrivateProjects []string
	OutDir          string
}

// copyReservedKinds copies the test's database in a second process of the test binary, the only one
// that admits author-only issues and documents. An admission holds for a process's life, and no
// server starts in a process that admits a kind whose rows its meaning graphs would serve to every
// reader of a project. The test calls copyReservedKindsHere before it does anything else.
func copyReservedKinds(t *testing.T, database *store.Store, asked reservedKindsCopy) {
	t.Helper()
	asked.Database = database.Pool.Config().ConnString()
	encoded, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], 45*time.Second, "^"+t.Name()+"$",
		reservedKindsTestEnv+"="+t.Name(), reservedKindsCopyEnv+"="+string(encoded))
	if err != nil {
		t.Fatalf("the process that copies the database: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, reservedKindsCopied) {
		t.Fatalf("the process that copies the database ended and did not say %q\nstdout:\n%s\nstderr:\n%s", reservedKindsCopied, stdout, stderr)
	}
}

// copyReservedKindsHere makes the copy that copyReservedKinds asks for and answers true where this
// process is the one it started for t, and skips t where the process was started for another test.
func copyReservedKindsHere(t *testing.T) bool {
	t.Helper()
	of := os.Getenv(reservedKindsTestEnv)
	if of == "" {
		return false
	}
	if of != t.Name() {
		t.Skipf("this process copies the database of %s", of)
	}
	var asked reservedKindsCopy
	if err := json.Unmarshal([]byte(os.Getenv(reservedKindsCopyEnv)), &asked); err != nil {
		t.Fatalf("decode the copy to make: %v", err)
	}
	graphstore.AdmitAuthorOnly(graphstore.KindArtifact, graphstore.KindIssue)
	database, err := store.Open(t.Context(), asked.Database)
	if err != nil {
		t.Fatalf("open the test's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: asked.Multiple, PrivateProjects: asked.PrivateProjects, OutDir: asked.OutDir,
		SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	t.Log(reservedKindsCopied)
	return true
}
