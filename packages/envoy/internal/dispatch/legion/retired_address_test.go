package legion

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// earlierReleaseWrite is the statement the release before this one writes a setting with, under
// the lock of the setting's row (`select … for update`) and with no read-source lock: it moves
// state_url and updated_at alone, updated_at to its transaction's now(), and names no retirement.
const earlierReleaseWrite = `update legion_settings set state_url = $2, updated_at = now() where project = $1`

// TestAWriteOfAnEarlierReleaseTypesARetiredAddressAgain: two builds serve one database while a
// release rolls and after a rollback, and the release before this one writes a setting by moving
// its URL and updated_at alone, naming no retirement. Its write onto a retired address types the
// address all the same: the setting carries no retirement, so its GET answers it; the read source
// is typed, so the daemon's boot and each take-over read it whole (ReadReasonAddress); and the
// daemon's next good snapshot answer retires it again (retireAddress).
func TestAWriteOfAnEarlierReleaseTypesARetiredAddressAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const retiredURL, writtenURL = "http://legion-infra.internal:13370", "http://legion-infra-2.internal:13370"
	seedTypedProject(t, database, "INFRA", retiredURL)
	if !retireAsARecordDoes(t, database, "INFRA") {
		t.Fatalf("retireAddress of INFRA's typed address answered false, want it retired")
	}
	requireRetired(t, database, "INFRA's retired address", retiredURL, true)

	if _, err := database.Pool.Exec(t.Context(), earlierReleaseWrite, "INFRA", writtenURL); err != nil {
		t.Fatalf("write INFRA's setting as the release before this one writes it: %v", err)
	}
	requireRetired(t, database, "INFRA's address an earlier release wrote onto its retired one", writtenURL, false)

	if !retireAsARecordDoes(t, database, "INFRA") {
		t.Errorf("retireAddress of the address an earlier release wrote answered false, want it retired")
	}
	requireRetired(t, database, "INFRA's address after its daemon's next good snapshot answer", writtenURL, true)
}

// TestARetirementInsideAnEarlierReleasesWriteLeavesTheWrittenAddressTyped: the release before
// this one dates its write at its transaction's start and takes no read-source lock, so a
// retirement can commit between that transaction's BEGIN and its update. The write then lands
// with an updated_at below the retirement's time, though it is the later write: what the person
// typed is the address the GET answers, and the read source is typed, so the daemon's boot and
// each take-over read it whole and its next good snapshot answer retires it.
func TestARetirementInsideAnEarlierReleasesWriteLeavesTheWrittenAddressTyped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const typedURL, writtenURL = "http://legion-infra.internal:13370", "http://legion-infra-2.internal:13370"
	seedTypedProject(t, database, "INFRA", typedURL)
	requireRetired(t, database, "INFRA's typed address", typedURL, false)

	write, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the earlier release's write of INFRA's setting: %v", err)
	}
	t.Cleanup(func() { _ = write.Rollback(context.Background()) })
	if !retireAsARecordDoes(t, database, "INFRA") {
		t.Fatalf("retireAddress of INFRA's typed address answered false, want it retired")
	}
	var locked string
	if err := write.QueryRow(t.Context(), `select state_url from legion_settings where project = $1 for update`, "INFRA").Scan(&locked); err != nil {
		t.Fatalf("lock INFRA's setting as the earlier release's write does: %v", err)
	}
	if _, err := write.Exec(t.Context(), earlierReleaseWrite, "INFRA", writtenURL); err != nil {
		t.Fatalf("write INFRA's setting as the earlier release writes it: %v", err)
	}
	if err := write.Commit(t.Context()); err != nil {
		t.Fatalf("commit the earlier release's write of INFRA's setting: %v", err)
	}

	// The interleaving itself: the write's updated_at, its BEGIN, is below the retirement's time.
	var datedBefore bool
	if err := database.Pool.QueryRow(t.Context(), `select updated_at < retired_at from legion_settings where project = $1`, "INFRA").Scan(&datedBefore); err != nil {
		t.Fatalf("read INFRA's setting's times: %v", err)
	}
	if !datedBefore {
		t.Fatalf("the earlier release's write is dated at or after the retirement it waited on, so this case is not the interleaving it names")
	}
	requireRetired(t, database, "INFRA's address an earlier release's write wrote over a retirement it began before", writtenURL, false)

	if !retireAsARecordDoes(t, database, "INFRA") {
		t.Errorf("retireAddress of the address the earlier release wrote answered false, want it retired")
	}
	requireRetired(t, database, "INFRA's written address after its daemon's next good snapshot answer", writtenURL, true)
}

// retireAsARecordDoes retires project's typed address in a transaction of its own that first takes
// the project's read-source lock alone, as the record of a good snapshot read does (lockRecord),
// and answers what retireAddress answered.
func retireAsARecordDoes(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the transaction of %s's retirement: %v", project, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := takeReadSourceLock(t.Context(), tx, lockReadSourceWrite, project); err != nil {
		t.Fatalf("take %s's read-source lock: %v", project, err)
	}
	retired, err := retireAddress(t.Context(), tx, project)
	if err != nil {
		t.Fatalf("retire %s's address: %v", project, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit %s's retirement: %v", project, err)
	}
	return retired
}

// requireRetired fails unless project's setting names stateURL, retired or typed as retired says,
// as each reader of the retirement reads it: the setting (GetSettings, which the GET answers from),
// the intake's read source (readSource, ReadSource.typed) and a reader's (ReadSourceOf).
func requireRetired(t *testing.T, database *store.Store, what, stateURL string, retired bool) {
	t.Helper()
	const project = "INFRA"
	setting, err := GetSettings(t.Context(), database.Pool, project)
	if err != nil || setting.StateURL != stateURL || (setting.RetiredAt != nil) != retired {
		t.Errorf("%s: the setting is %+v (%v), want %s retired %t", what, setting, err, stateURL, retired)
	}
	source, found, err := readSource(t.Context(), database.Pool, project, false)
	if err != nil || !found || source.StateURL != stateURL || source.typed() == retired {
		t.Errorf("%s: the intake's read source is %+v (found %v, %v), want %s typed %t", what, source, found, err, stateURL, !retired)
	}
	read, err := ReadSourceOf(t.Context(), database.Pool, project)
	if err != nil || read.StateURL != stateURL || (read.RetiredAt != nil) != retired {
		t.Errorf("%s: a reader's read source is %+v (%v), want %s retired %t", what, read, err, stateURL, retired)
	}
}
