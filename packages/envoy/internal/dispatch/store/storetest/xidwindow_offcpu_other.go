//go:build !linux

package storetest

// xidOffCPUSources answers every source not exposed: the rig reads no thread's clocks off Linux
// (xidwindow_threadclock_other.go), so it has no gap to break down.
func xidOffCPUSources() xidOffCPUSourceStates {
	none := xidDelaySource{why: "not Linux"}
	return xidOffCPUSourceStates{taskstats: none, statBlkio: none}
}
