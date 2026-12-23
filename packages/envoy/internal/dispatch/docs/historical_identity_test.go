package docs_test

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

const historicalIdentityChild = "PMDOC_HISTORICAL_IDENTITY_CHILD"

const historicalIdentityRestart = "^TestHistoricalIdentityUsesVersionAndPath$/^restart$"

const historicalIdentityLine = "historical identity: "

var historicalVersions = []docs.LegacyVersion{
	{ArtifactID: uuid.MustParse(docstest.HistoryA1), Number: 1, RefKey: docstest.HistoryA1RefKey, Markdown: docstest.HistoryA1Markdown},
	{ArtifactID: uuid.MustParse(docstest.HistoryA1), Number: 2, RefKey: docstest.HistoryA1RefKey, Markdown: docstest.HistoryA1Markdown},
	{ArtifactID: uuid.MustParse(docstest.HistoryCollisionsDocument), Number: 1, RefKey: docstest.HistoryCollisionsRefKey, Markdown: docstest.HistoryCollisions},
	{ArtifactID: uuid.MustParse(docstest.HistoryRepeatedIDsDocument), Number: 1, RefKey: docstest.HistoryRepeatedIDsRefKey, Markdown: docstest.HistoryRepeatedIDs},
}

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
			for _, identity := range built {
				fmt.Println(historicalIdentityLine + identity)
			}
			return
		}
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
