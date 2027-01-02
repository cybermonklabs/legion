package pgsettings

import "testing"

// TestPGSettingsAPISmallOnPostgresDispatch prints the settings of the server of a small target on the service postgres_dispatch (//bazel/postgres:server_dispatch): CI's memory branch.
func TestPGSettingsAPISmallOnPostgresDispatch(t *testing.T) {
	dump(t)
}
