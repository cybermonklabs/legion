package pgsettings

import "testing"

// TestPGSettingsAPIMediumOnPostgresDispatch prints the settings of the server of a medium target on the service postgres_dispatch (//bazel/postgres:server_dispatch, medium_shm_mib 2048), the size and service of the Dispatch API test packages: CI's memory branch.
func TestPGSettingsAPIMediumOnPostgresDispatch(t *testing.T) {
	dump(t)
}
