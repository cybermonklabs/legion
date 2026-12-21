// Command connections prints testlimits.FullSizeServerConnections: the connections a Dispatch test
// lane's Postgres must allow beyond its superuser reserve (superuser_reserved_connections).
//
// .github/scripts/pg-connection-ceiling.test.sh holds this number at or below the room that
// .github/scripts/postgres-service-settings.sh's command line gives a CI lane's server, beyond
// Postgres's default superuser reserve, so no workflow or script holds the number.
//
// With -process it prints store.ConnectionsPerProcess instead: the most connections one Dispatch
// server process opens. packages/pi-legion/scripts/skill-scenarios/rig.sh sizes each concurrent
// run's share of its batch's Postgres by it, so that script holds no number either.
package main

import (
	"flag"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func main() {
	process := flag.Bool("process", false, "print store.ConnectionsPerProcess, the most connections one Dispatch server process opens")
	flag.Parse()
	if *process {
		fmt.Println(store.ConnectionsPerProcess)
		return
	}
	fmt.Println(testlimits.FullSizeServerConnections)
}
