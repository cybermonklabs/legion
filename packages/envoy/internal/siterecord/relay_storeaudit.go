//go:build storeaudit

package siterecord

import (
	"fmt"
	"os"
	"runtime/metrics"
)

var refusalPath = os.Getenv(sitesVariable)

// RelayNilRecover checks the ambiguity boundary of a relay's nil recover branch.
// The relay must not call it from its non-nil panic branch.
func RelayNilRecover() {
	samples := [1]metrics.Sample{{Name: "/godebug/non-default-behavior/panicnil:events"}}
	metrics.Read(samples[:])
	if samples[0].Value.Kind() == metrics.KindUint64 && samples[0].Value.Uint64() == 0 {
		return
	}
	if refusalPath != "" {
		write(refusalPath, record{Event: "legacy_nil_panic"})
	}
	fmt.Fprintln(os.Stderr, "siterecord: legacy_nil_panic prevents recovery-relay evidence")
	os.Exit(86)
}
