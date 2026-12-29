package calloutinventory

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Of is the protected-consumer inventory of a test's auth service that lists services. daemonProjects
// is that service's natscallout.Deps.DaemonProjects, or nil: a deployment's inventory names those
// projects too. A list left empty holds one fixture entry, since the service refuses an empty one.
func Of(services []config.NATSService, daemonProjects func(account, issuer string) ([]string, bool)) (*natsgrant.ProtectedConsumers, error) {
	var projects, machines []string
	for _, entry := range services {
		projects = append(projects, entry.Projects...)
		if daemonProjects != nil {
			issuers := entry.Issuers
			if len(issuers) == 0 {
				issuers = []string{""}
			}
			for _, issuer := range issuers {
				exchanged, _ := daemonProjects(entry.Account.Address, issuer)
				projects = append(projects, exchanged...)
			}
		}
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
