//go:build testhooks

package app_test

func init() { everyRouteDeps.TestHooks.Enabled = true }
