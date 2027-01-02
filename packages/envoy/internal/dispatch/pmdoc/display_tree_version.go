package pmdoc

import "sync/atomic"

const DisplayTreeVersion = 12

var displayTreeVersionNow = func() *atomic.Int64 {
	version := &atomic.Int64{}
	version.Store(DisplayTreeVersion)
	return version
}()

func DisplayTreeVersionNow() int { return int(displayTreeVersionNow.Load()) }

// PlantedUnreachable has no caller.
func PlantedUnreachable() int { return 7 }

const plantedForHooks = 1

const plantedForTests = 2
