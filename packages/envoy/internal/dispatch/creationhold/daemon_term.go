package creationhold

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// GateBlocksFromDispatch is the number of the daemon contract entry gate-blocks-from-dispatch
// (packages/daemon/internal/api/contract_20261221072851_gate-blocks-from-dispatch.go), the first
// contract whose daemon reads requirements and checks only from Dispatch's own block reads, and so
// reads a typed block that holds a list. The daemon numbers an entry by its place in main's
// first-parent order of entries, after LastNumberedContract (packages/daemon/internal/api/
// contracts.go, scripts/daemon-contract-order.sh), and no file of the daemon holds the number;
// Dispatch cannot import that registry, so this is the number main's order gives the entry. It
// is the contracts kit's, which the page reads too when it names N.
const GateBlocksFromDispatch = contracts.GateBlocksFromDispatchContract

// DeclarationPeriod is the daemon's fixed period between two declarations of its contract
// (contractDeclarationEvery in packages/daemon/internal/daemon/daemon_credentials.go): it repeats
// its boot whoami that often, paused or idle. A record that no request renewed for two periods
// counts as lapsed.
const DeclarationPeriod = 5 * time.Minute

// leasePeriodNow is the period the lease and the renewal throttle read: DeclarationPeriod in every
// server, and shorter only in a test boot, which cannot wait out minutes.
var leasePeriodNow = func() *atomic.Int64 {
	period := &atomic.Int64{}
	period.Store(int64(DeclarationPeriod))
	return period
}()

func leasePeriod() time.Duration { return time.Duration(leasePeriodNow.Load()) }

// SetLeasePeriodForTest makes the lease read period in place of DeclarationPeriod until the
// function it answers puts the period it found back. It is for tests and a test boot alone: a
// server whose lease were shorter than the daemons' period would hold creation for a daemon that
// renews on time.
func SetLeasePeriodForTest(period time.Duration) (restore func()) {
	previous := leasePeriodNow.Swap(int64(period))
	return func() { leasePeriodNow.Store(previous) }
}
