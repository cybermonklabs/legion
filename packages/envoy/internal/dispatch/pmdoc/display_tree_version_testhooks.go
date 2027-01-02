//go:build testhooks

package pmdoc

func SetDisplayTreeVersionForTest(version int) (restore func()) {
	previous := displayTreeVersionNow.Swap(int64(version))
	return func() { displayTreeVersionNow.Store(previous) }
}

// PlantedHookRead reads a constant.
func PlantedHookRead() int { return plantedForHooks }
