//go:build !race

package docs

// xidLoadProcs is the process's Ps in TestXidWindowKeepsD6WhenTheLoadHoldsThePs, whatever the
// machine: as many as the forced runs use (forced.sh sets GOMAXPROCS=8).
const xidLoadProcs = 8
