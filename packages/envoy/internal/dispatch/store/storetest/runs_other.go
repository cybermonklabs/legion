//go:build !linux

package storetest

import (
	"errors"
	"runtime"
)

// claimRun draws this binary's run. On this platform storetest makes no run record: it reads no
// boot id of the running kernel, so no sweep could tell a record this kernel's locks speak for
// from another kernel's, and each sweep keeps every run's databases (untrustedRecords).
func claimRun() (string, error) { return randomSuffix() }

func runRecords() string { return "" }

func removeRunRecord() {}

func bootID() (string, error) {
	return "", errors.New("storetest reads no kernel boot id on " + runtime.GOOS)
}

func untrustedRecords(string) string {
	return "storetest keeps no run records on " + runtime.GOOS
}

func takeEndedRun(dir, _, _ string) (int, bool, string) { return -1, false, untrustedRecords(dir) }

func releaseEndedRun(string, string, int, bool) {}
