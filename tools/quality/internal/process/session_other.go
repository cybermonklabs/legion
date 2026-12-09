//go:build !unix

package process

// Non-Unix platforms retain exec.CommandContext's existing Cancel, which kills only the direct
// child. They provide no session or process-group isolation and do not clean up descendants.
// CommandContext still sets WaitDelay to bound the wait on inherited output pipes.
func configure(*Command) {}
