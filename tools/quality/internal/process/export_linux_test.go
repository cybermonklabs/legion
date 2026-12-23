//go:build linux

package process

import "errors"

func AlsoStopSessionAtForTest(c *Command, proc string) {
	cancel := c.Cancel
	c.Cancel = func() error {
		c.cleanupErr = errors.Join(cancel(), stopSessionAt(proc, c.Process.Pid))
		return c.cleanupErr
	}
}

func StopSessionAtForTest(c *Command, proc string) {
	c.Cancel = func() error {
		c.cleanupErr = stopSessionAt(proc, c.Process.Pid)
		return c.cleanupErr
	}
}
