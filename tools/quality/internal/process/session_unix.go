//go:build unix

package process

func configure(c *Command) {
	isolate(c.Cmd)
	c.Cancel = func() error {
		c.cleanupErr = stopSession(c.Process.Pid)
		return c.cleanupErr
	}
}
