package pmdoc

// DisplayCacheHeld is the bytes the display-tree cache holds now, which GET /metrics shows.
func DisplayCacheHeld() int64 {
	return displayCache().Held()
}
