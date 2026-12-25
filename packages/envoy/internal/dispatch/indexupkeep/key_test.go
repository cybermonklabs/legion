package indexupkeep

import (
	"encoding/binary"
	"testing"
	"time"
)

// TestTheKeySpellsUPKP: the maintenance key's namespace is UPKP in the two-int advisory space, as
// the freeze's FRZE is, so an operator reading pg_locks' classid can tell it, and the loop's lease
// and its interval are the ones the server registers.
func TestTheKeySpellsUPKP(t *testing.T) {
	t.Parallel()
	var spelled [4]byte
	binary.BigEndian.PutUint32(spelled[:], uint32(KeyNamespace))
	if string(spelled[:]) != "UPKP" || KeyNamespace != 1431325520 {
		t.Errorf("KeyNamespace = %d, spelled %q, want 1431325520, UPKP", KeyNamespace, spelled[:])
	}
	if Lease != "index-upkeep" || Interval != time.Minute {
		t.Errorf("Lease = %q and Interval = %v, want index-upkeep and 1m", Lease, Interval)
	}
}
