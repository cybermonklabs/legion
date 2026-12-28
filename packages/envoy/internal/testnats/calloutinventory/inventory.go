package calloutinventory

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Of is the protected-consumer inventory of a test's auth service that lists services. A list they
// leave empty holds one fixture entry, since the service refuses an empty one.
func Of(services []config.NATSService) (*natsgrant.ProtectedConsumers, error) {
	var projects, machines []string
	for _, entry := range services {
		projects = append(projects, entry.Projects...)
		if entry.MachineID != "" {
			machines = append(machines, entry.MachineID)
		}
	}
	return natsgrant.NewProtectedConsumers(distinctOr(projects, "FIXTURE"), distinctOr(machines, "fixture-listener"))
}

func distinctOr(entries []string, fixture string) []string {
	if len(entries) == 0 {
		return []string{fixture}
	}
	slices.Sort(entries)
	return slices.Compact(entries)
}
