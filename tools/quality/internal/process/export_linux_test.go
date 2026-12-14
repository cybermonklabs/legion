//go:build linux

package process

import "errors"

// FailSessionScanForTest first stops the real owned session, then runs the same cleanup against
// an owned proc fixture. Keeping this bridge in a test file exposes no production control API.
func FailSessionScanForTest(c *Command, proc string) {
	cancel := c.Cancel
	c.Cancel = func() error {
		c.cleanupErr = errors.Join(cancel(), stopSessionAt(proc, c.Process.Pid))
		return c.cleanupErr
	}
}
