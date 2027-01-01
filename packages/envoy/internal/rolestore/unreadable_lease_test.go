package rolestore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheCopyOfTheLeasesNamesALeaseThatTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	held, damaged := string(storetest.Record("held")), string(storetest.Record("damaged"))
	conn := kvwatchtest.StartDamagedBucket(t, bus.RoleLeasesBucket, damaged,
		[2]string{"ACME.architect", held}, [2]string{"ACME.reviewer", damaged}, [2]string{"ACME.tester", held})
	leases, err := rolestore.OpenBucket(testwait.Context(t), conn, bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	all, end, err := rolestore.Follow(testwait.Context(t), leases)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(end)
	copied := testwait.Until(t, "the copy to be whole beside the writes of one role", func() (map[string][]byte, bool) {
		rolestoretest.Put(t, conn, bus.RoleLeasesBucket, "ACME.writer", storetest.Record("held"))
		copied, err := all(testwait.Context(t))
		return copied, err == nil
	})
	if value, named := copied["ACME.reviewer"]; !named || value != nil || len(copied) != 4 {
		t.Errorf("the copy has %q, want four roles, with no value under ACME.reviewer", copied)
	}
}
