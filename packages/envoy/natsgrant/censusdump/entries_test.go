package censusdump_test

import (
	"strconv"

	"github.com/sjawhar/envoy/natsgrant"
)

func censusEntries() map[string][]string {
	entries := map[string][]string{}
	for _, kind := range []string{"dispatch", "dispatch-listener", "listener", "webhook-listener", "edge-listener"} {
		for _, all := range []bool{true, false} {
			var projects []string
			if !all {
				projects = []string{censusProject}
			}
			key := kind + " all=" + strconv.FormatBool(all)
			grant, err := natsgrant.ListenerEntry(kind, censusMachine, censusStoreWords(), all, projects)
			if err != nil {
				entries[key] = []string{"error " + err.Error()}
				continue
			}
			entries[key] = censusRights(grant)
		}
	}
	return entries
}
