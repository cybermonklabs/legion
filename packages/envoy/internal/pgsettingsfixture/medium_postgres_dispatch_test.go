package pgsettingsfixture

import "testing"

// TestPGSettingsMediumOnPostgresDispatch prints the settings of the server of a medium target on the service postgres_dispatch (//bazel/postgres:server_dispatch, medium_shm_mib 2048).
func TestPGSettingsMediumOnPostgresDispatch(t *testing.T) {
	dump(t)
}
