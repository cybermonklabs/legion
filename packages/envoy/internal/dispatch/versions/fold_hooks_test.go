//go:build testhooks

package versions_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Not parallel: it sets the hook of every fold in the process.
func TestAVersionThatChangesAfterTheCutIsCutAgain(t *testing.T) {
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "changes", 100)
	before := wordsRead(t, db, id, "v.search")
	changes := 1
	versions.SetBeforeFoldForTest(t, func(_ string, section int) {
		if section == 41 && changes > 0 {
			changes--
			storetest.PastTheTriggers(t, db, "change a version", fmt.Sprintf(`update artifact_versions set search = '''changed'':7'::tsvector where artifact_id = '%s' and number = 47`, id))
		}
	})
	if report := foldOnce(t, db, versions.DefaultFoldLimits); report.Skipped != 1 || report.Versions != 40 || report.Failed != 0 {
		t.Errorf("the fold did %+v, want the 40 versions before the change folded and the section given back", report)
	}
	before[47] = "'changed':7"
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(100)) {
		t.Errorf("these versions are folded: %v, want 1 to 100", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

// Not parallel: it sets the hook of every fold in the process.
func TestAFoldThatStopsGoesOnWhereItStopped(t *testing.T) {
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "stops", 100)
	before := wordsRead(t, db, id, "v.search")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	versions.SetBeforeFoldForTest(t, func(_ string, section int) {
		if section == 61 {
			stop()
		}
	})
	if _, err := versions.Fold(ctx, db.Pool, docs.TryLockDocumentRoom, noSpecs, versions.DefaultFoldLimits, passLogger(t)); !errors.Is(err, context.Canceled) {
		t.Errorf("the stopped fold answers %v, want the cancellation", err)
	}
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(60)) {
		t.Errorf("after the stop these versions are folded: %v, want 1 to 60", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(100)) {
		t.Errorf("once it went on these versions are folded: %v, want 1 to 100", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}
