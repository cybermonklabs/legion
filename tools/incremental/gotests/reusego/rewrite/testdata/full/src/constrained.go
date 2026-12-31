//go:build linux && !race

package full

// Native names the platform this file is built for.
func Native() string { return "linux" }
