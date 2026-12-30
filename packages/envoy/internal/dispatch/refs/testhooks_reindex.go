//go:build testhooks

package refs

var afterReindexPlan func()

// OnReindexPlanForTest sets the hook a re-index runs once it has planned, before it compares the
// served block schema with the one it read under. nil clears it.
func OnReindexPlanForTest(hook func()) {
	afterReindexPlan = hook
}

func reindexPlanned() {
	if afterReindexPlan != nil {
		afterReindexPlan()
	}
}
