package testport

// RetryAddressInUse is the negative control of #8046: one attempt, no retry. Not for merge.
func RetryAddressInUse(start func() error) error {
	return start()
}
