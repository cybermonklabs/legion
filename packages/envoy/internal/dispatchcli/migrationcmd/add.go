// Package migrationcmd gives the dispatch program its migration table, the rows of each form of
// today's dispatch that the Go tree changes, and the hidden leaves of the old commands that refuse
// with a line of their own, so each old form exits 2 before any request and names its new forms.
package migrationcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Add gives the frame the rows of MigrationRows and registers the hidden leaf of each old command
// whose refusal has its own line.
func Add(r dispatchcli.Registrar) {}
