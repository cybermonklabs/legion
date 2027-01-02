package pgsettingsfixture

import "testing"

// TestPGSettingsSmallOnPostgres prints the settings of the server of a small target on the service postgres (//bazel/postgres:server).
func TestPGSettingsSmallOnPostgres(t *testing.T) {
	dump(t)
}
