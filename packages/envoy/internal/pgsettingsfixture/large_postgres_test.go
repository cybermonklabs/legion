package pgsettingsfixture

import "testing"

// TestPGSettingsLargeOnPostgres prints the settings of the server of a large target on the service postgres (//bazel/postgres:server).
func TestPGSettingsLargeOnPostgres(t *testing.T) {
	dump(t)
}
