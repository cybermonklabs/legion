package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
)

func TestTheNewestBaselineHasACalibrationOfItsOwn(t *testing.T) {
	t.Parallel()
	set, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	record, err := calibration.InForce()
	if err != nil {
		t.Fatal(err)
	}
	if err := record.Measures(set); err != nil {
		t.Error(err)
	}
}
