package api

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// The head's half of c-unversioned-parent, a test for each kind. Two servers take the cases of one
// kind, one with the rows the second reader may not read and one without them. The subject of each
// case has, for each reader, the parent the stored rows give by the rule of
// apitest.UnversionedParentCase.Parent, with no version; and the second reader's answers are the
// same on both databases. packages/envoy/cmd/dispatch compares both with the merge base's build.

//nolint:paralleltest // for the reason TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead gives.
func TestAHiddenRowChangesNoUnversionedParentOfARisk(t *testing.T) {
	requireUnversionedParentsWithoutHiddenRows(t, graphstore.KindRisk)
}

//nolint:paralleltest // for the reason TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead gives.
func TestAHiddenRowChangesNoUnversionedParentOfALens(t *testing.T) {
	requireUnversionedParentsWithoutHiddenRows(t, graphstore.KindLens)
}

//nolint:paralleltest // for the reason TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead gives.
func TestAHiddenRowChangesNoUnversionedParentOfAFinding(t *testing.T) {
	requireUnversionedParentsWithoutHiddenRows(t, graphstore.KindLensBlock)
}

func requireUnversionedParentsWithoutHiddenRows(t *testing.T, kind string) {
	t.Helper()
	full, fullClient := referencesAccessServer(t)
	without, withoutClient := referencesAccessServer(t)
	fullWorld := apitest.SeedUnversionedParents(t, fullClient, full, kind)
	withoutWorld := apitest.SeedUnversionedParentsWithout(t, withoutClient, without, fullWorld)
	apitest.PrepareReferencesAccessScalars(t, fullWorld.ReferencesAccessWorld, withoutWorld.ReferencesAccessWorld)

	answer := func(server string, world *apitest.UnversionedParentWorld, client apitest.Client, read apitest.UnversionedParentRead) []byte {
		status, body := client.Do(t, read.Method, read.Path, nil, read.Login, read.Header)
		answered := world.Normalize(status, body)
		if status != http.StatusOK || bytes.Contains(answered, []byte("{UNLABELLED")) {
			t.Errorf("%s: %s answers %s", read.Name, server, answered)
		}
		world.RequireParents(t, server, read, answered)
		return answered
	}
	withoutReads := withoutWorld.ParentReads()
	for index, read := range fullWorld.ParentReads() {
		onFull := answer("the seed's server", fullWorld, fullClient, read)
		onWithout := answer("the server without the second reader's rows", withoutWorld, withoutClient, withoutReads[index])
		if read.Login == apitest.ReferencesAccessSecondReader && !bytes.Equal(onFull, onWithout) {
			t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read: %s",
				read.Name, referencesAccessDifference(onFull, onWithout))
		}
	}
}
