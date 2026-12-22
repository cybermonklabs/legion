//go:build linux

package process

import "errors"

// AlsoStopSessionAtForTest first stops the real owned session, then runs the same cleanup against
// an owned proc fixture. Keeping this bridge in a test file exposes no production control API.
func AlsoStopSessionAtForTest(c *Command, proc string) {
	cancel := c.Cancel
	c.Cancel = func() error {
		c.cleanupErr = errors.Join(cancel(), stopSessionAt(proc, c.Process.Pid))
		return c.cleanupErr
	}
}

// StopSessionAtForTest makes the command's cancellation stop its session through the proc root
// proc alone, so a test can plant a slow entry in the proc root the cleanup is given.
func StopSessionAtForTest(c *Command, proc string) {
	c.Cancel = func() error {
		c.cleanupErr = stopSessionAt(proc, c.Process.Pid)
		return c.cleanupErr
	}
}
