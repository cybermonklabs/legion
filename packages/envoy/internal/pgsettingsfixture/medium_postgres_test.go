package pgsettingsfixture

import "testing"

// TestPGSettingsMediumOnPostgres prints the settings of the server of a medium target on the service postgres (//bazel/postgres:server, no medium_shm_mib).
func TestPGSettingsMediumOnPostgres(t *testing.T) {
	dump(t)
}
