package pmdoc_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// historicalIdentityChild marks the copy of this test binary the restart row starts, with
// -test.run naming that row alone (historicalIdentityRestart). In the copy the row reads the mark,
// prints the identities its own process builds and starts no copy of its own. A copy of this kind
// runs its one named row with or without the package's TestMain
// (docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md).
const historicalIdentityChild = "PMDOC_HISTORICAL_IDENTITY_CHILD"

// historicalIdentityRestart is the -test.run pattern that names the restart row alone.
const historicalIdentityRestart = "^TestHistoricalIdentityUsesVersionAndPath$/^restart$"

// historicalIdentityLine opens each identity the restart row's copy prints.
const historicalIdentityLine = "historical identity: "

// historicalVersions are the stored versions the restart row builds: A1's version 1 and the same
// bytes stored as version 2, the version whose first two blocks save the third block's candidate
// id and its first suffix, and the one that saves one id on two blocks.
var historicalVersions = []docs.LegacyVersion{
	{ArtifactID: uuid.MustParse(docstest.HistoryA1), Number: 1, RefKey: docstest.HistoryA1RefKey, Markdown: docstest.HistoryA1Markdown},
	{ArtifactID: uuid.MustParse(docstest.HistoryA1), Number: 2, RefKey: docstest.HistoryA1RefKey, Markdown: docstest.HistoryA1Markdown},
	{ArtifactID: uuid.MustParse(docstest.HistoryCollisionsDocument), Number: 1, RefKey: docstest.HistoryCollisionsRefKey, Markdown: docstest.HistoryCollisions},
	{ArtifactID: uuid.MustParse(docstest.HistoryRepeatedIDsDocument), Number: 1, RefKey: docstest.HistoryRepeatedIDsRefKey, Markdown: docstest.HistoryRepeatedIDs},
}

// historicalIdentities is each block of each of historicalVersions, through the one factory of
// historical identities (docs.BuildLegacySourceView), as one line in the views' order: its
// version, its path, its node id and its block id.
func historicalIdentities(t *testing.T) []string {
	t.Helper()
	var lines []string
	for _, version := range historicalVersions {
		view, err := docs.BuildLegacySourceView(version)
		if err != nil {
			t.Fatalf("build the source view of version %d of %s: %v", version.Number, version.ArtifactID, err)
		}
		for _, block := range view.Blocks {
			lines = append(lines, fmt.Sprintf("%s@%d %s %s %s", version.ArtifactID, version.Number, block.Path, block.ID, block.BlockID))
		}
	}
	return lines
}

// A stored version's block has one identity, which the version's document, its number and the
// block's path in its whole parse decide, and nothing of the process that builds it: another
// process builds the same identities of each version. Docs' tests hold each case's identities to
// its literals (TestHistoricalMissingIDsAreVersionScopedAndCollisionSafe).
func TestHistoricalIdentityUsesVersionAndPath(t *testing.T) {
	t.Parallel()

	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		built := historicalIdentities(t)
		if os.Getenv(historicalIdentityChild) != "" {
			// This process is the copy the row starts below: it prints what it built.
			for _, identity := range built {
				fmt.Println(historicalIdentityLine + identity)
			}
			return
		}
		// The child's -timeout is 0: it builds four small views, and the binary's own deadline,
		// which RunChild's wait ends at, is the hang guard.
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], 0, historicalIdentityRestart, historicalIdentityChild+"=1")
		if err != nil {
			t.Fatalf("the child process failed: %v\n%s%s", err, stdout, stderr)
		}
		var got []string
		for line := range strings.SplitSeq(stdout, "\n") {
			if identity, printed := strings.CutPrefix(line, historicalIdentityLine); printed {
				got = append(got, identity)
			}
		}
		if !slices.Equal(got, built) {
			t.Fatalf("another process answers the identities\n%s\nwant this process's\n%s", strings.Join(got, "\n"), strings.Join(built, "\n"))
		}
	})
}
