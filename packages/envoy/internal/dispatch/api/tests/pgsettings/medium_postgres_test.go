package pgsettings

import "testing"

// TestPGSettingsAPIMediumOnPostgres prints the settings of the server of a medium target on the service postgres (//bazel/postgres:server, no medium_shm_mib): CI's branch of the test's directory.
func TestPGSettingsAPIMediumOnPostgres(t *testing.T) {
	dump(t)
}
