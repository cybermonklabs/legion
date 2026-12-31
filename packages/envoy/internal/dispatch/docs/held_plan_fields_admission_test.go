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

// While a process creates the held plan fields, a page of a release that creates them, which reads
// and creates up to version 25, and a page of this build that creates none of them both stay
// writable, and a page that reads up to version 24 does not. While it creates none, the page that
// creates up to 25 is not writable, since this build creates less than that page does.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema and sets what the process creates.
func TestThePagesOfBothReleasesWriteWhileTheHeldPlanFieldsAreCreated(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	pool := storetest.Open(t).Pool
	testcleanup.Add(t, func() { pmdoc.CreateHeldPlanFields(false) })
	serve := func(on bool) schemaFleet {
		t.Helper()
		pmdoc.CreateHeldPlanFields(on)
		if err := schemanodes.InstallFromStore(context.Background(), pool); err != nil {
			t.Fatalf("install the store's schema with the held plan fields created: %t: %v", on, err)
		}
		return schemaFleet{minVersion: pmdoc.SchemaVersion(), maxCreatable: pmdoc.SchemaCreatable()}
	}
	closed := serve(false)
	own := schemaPage{version: closed.minVersion, creatable: closed.maxCreatable, valid: true}
	creating := schemaPage{version: 25, creatable: 25, valid: true}
	below := schemaPage{version: 24, creatable: closed.maxCreatable, valid: true}
	open := serve(true)
	for _, row := range []struct {
		name  string
		fleet schemaFleet
		page  schemaPage
		want  bool
	}{
		{"on: a page that reads and creates up to 25", open, creating, true},
		{"on: a page of this build that creates none of the fields", open, own, true},
		{"on: a page that reads up to 24", open, below, false},
		{"off: a page that reads and creates up to 25", closed, creating, false},
		{"off: a page of this build that creates none of the fields", closed, own, true},
	} {
		if got := row.fleet.admits(row.page, 0); got != row.want {
			t.Errorf("%s: a process that reads up to %d and creates up to %d admits page %+v as writable: %t, want %t",
				row.name, row.fleet.minVersion, row.fleet.maxCreatable, row.page, got, row.want)
		}
	}
}
