package launchercmd

import "github.com/sjawhar/envoy/clikit"

// MigrationRows returns the launcher and daemon rows for the program's migration table.
func MigrationRows() []clikit.MigrationRow {
	return []clikit.MigrationRow{
		{Old: "dispatch start-task", Class: clikit.MigrationRetired, New: []string{"dispatch task start"}},
		{Old: "dispatch declare-wait", Class: clikit.MigrationRetired, New: []string{"dispatch task wait"}},
		{Old: "dispatch report", Class: clikit.MigrationUnchanged, Note: "Uses the started task under ENVOY_LAUNCHER_SOCKET."},
		{Old: "dispatch plan-register", Class: clikit.MigrationRetired, New: []string{"dispatch plan register REF@vN"}},
		{Old: "dispatch request-close", Class: clikit.MigrationRetired, New: []string{"dispatch issue close KEY --reason TEXT"}},
		{Old: "dispatch task take --task TASK --issue KEY", Class: clikit.MigrationSplit, New: []string{"dispatch task take TASK --issue KEY"}},
	}
}
