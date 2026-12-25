package api

// withLockHook stores the lock hook for a test, the only store of lockHook.
func withLockHook(hook func(string) error) { lockHook = hook }
