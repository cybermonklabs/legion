package legion

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAWriteOfAnEarlierReleaseTypesARetiredAddressAgain: two builds serve one database while a
// release rolls and after a rollback, and the release before this one writes a setting by moving
// its URL and updated_at alone, naming no retired_at. Its write onto a retired address types the
// address all the same: the setting carries no retirement, so its GET answers it; the read source
// is typed, so the daemon's boot and each take-over read it whole (ReadReasonAddress); and the
// daemon's next good snapshot answer retires it again (retireAddress).
func TestAWriteOfAnEarlierReleaseTypesARetiredAddressAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const retiredURL, writtenURL = "http://legion-infra.internal:13370", "http://legion-infra-2.internal:13370"
	seedLegionProject(t, database, "INFRA", retiredURL)
	requireRetired(t, database, "INFRA's seeded address", retiredURL, true)

	if _, err := database.Pool.Exec(t.Context(),
		`update legion_settings set state_url = $2, updated_at = now() where project = $1`, "INFRA", writtenURL); err != nil {
		t.Fatalf("write INFRA's setting as the release before this one writes it: %v", err)
	}
	requireRetired(t, database, "INFRA's address an earlier release wrote onto its retired one", writtenURL, false)

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the transaction of INFRA's retirement: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	retired, err := retireAddress(t.Context(), tx, "INFRA")
	if err != nil {
		t.Fatalf("retire INFRA's address: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit INFRA's retirement: %v", err)
	}
	if !retired {
		t.Errorf("retireAddress of the address an earlier release wrote answered false, want it retired")
	}
	requireRetired(t, database, "INFRA's address after its daemon's next good snapshot answer", writtenURL, true)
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
