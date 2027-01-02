package launchercmd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
)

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

func refuseMigration(table []clikit.MigrationRow, args []string) error {
	for _, row := range table {
		if (row.Class == clikit.MigrationRetired || row.Class == clikit.MigrationSplit) && matchesOld(row.Old, args) {
			return clikit.Usage(fmt.Sprintf("%s is retired. Use %s.", row.Old, strings.Join(row.New, " or ")))
		}
	}
	return nil
}

func matchesOld(old string, args []string) bool {
	switch old {
	case "dispatch task take --task TASK --issue KEY":
		if len(args) < 3 || args[0] != "task" || args[1] != "take" {
			return false
		}
		flags := args[2:]
		if end := slices.Index(flags, "--"); end != -1 {
			flags = flags[:end]
		}
		for i := 0; i < len(flags); i++ {
			switch flag := flags[i]; flag {
			case "--task":
				return true
			case "--issue", "--fields":
				i++
			default:
				if strings.HasPrefix(flag, "--task=") {
					return true
				}
			}
		}
		return false
	case "dispatch start-task", "dispatch declare-wait", "dispatch plan-register", "dispatch request-close", "dispatch report":
		return len(args) != 0 && old == "dispatch "+args[0]
	default:
		return false
	}
}
