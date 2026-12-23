//go:build testhooks

package schemanodes

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheInstalledSchemaIsOneAtomicValue proves the installed schema is one immutable value
// behind one pointer: it is reinstalled from the store while many goroutines read it, every
// reader sees a whole value, a read that fails leaves the installed value and is made again, a
// value that fails validation leaves the process on the schema it has and is read again after the
// retry interval, and a store above this build's version is installed at this build's own
// version, with the elements it reads and nothing else. That the reinstall runs on a goroutine of
// its own rather than in a notification handler (this package's one registration is a Wake, and
// the server's is RegisterWake's), and that the server's installer closes its document sockets on
// a switch, is the code-rule analyzer schemawake's (internal/lint/schemawake).
func TestTheInstalledSchemaIsOneAtomicValue(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	// The installed schema is process-wide. The hook puts back the one this binary booted
	// with once the test is over.
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))

	built := pmdoc.BuiltSchemaVersion()
	if built < 2 {
		t.Fatalf("this build's schema version is %d; the test needs two versions it can install", built)
	}
	addTheClaimType(t, ctx, pool)
	requireReadersSeeWholeValues(t, ctx, pool, built)
	requireAFailedReadKeepsTheValueAndIsMadeAgain(t, ctx)
	requireARefusedValueKeepsTheValueAndIsReadAgain(t, ctx, pool, built)
	requireAStoreAboveThisBuildIsInstalledAtItsOwnVersion(t, ctx, pool, built)
}
