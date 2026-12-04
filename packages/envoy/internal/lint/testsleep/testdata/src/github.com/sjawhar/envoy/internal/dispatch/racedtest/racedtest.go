// Package racedtest is a test helper whose files the race build alone selects hold its sleeps.
package racedtest

// Ready reports that the helper is set up.
func Ready() bool { return true }
