package docs

import "sync/atomic"

// INFRA-7437 throwaway, never committed: api's main-hold harness reads each settlement
// transaction's end through this, which settlement.go's copy in the harness branch calls.
var zzAfterSettleTransaction atomic.Pointer[func(room string)]

func (s *Service) ZZAfterSettleTransaction(hook func(room string)) {
	zzAfterSettleTransaction.Store(&hook)
}
