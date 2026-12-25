package main

import (
	"flag"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func main() {
	process := flag.Bool("process", false, "print store.ConnectionsPerProcess, the connection demand of a process that runs all roles at the default pool sizes")
	flag.Parse()
	if *process {
		fmt.Println(store.ConnectionsPerProcess)
		return
	}
	fmt.Println(testlimits.FullSizeServerConnections)
}
