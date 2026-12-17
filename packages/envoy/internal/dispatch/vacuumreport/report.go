// Package vacuumreport reads what a VACUUM (VERBOSE) report says of a table's heap. It imports the
// standard library alone, so the freeze and the index upkeep share it without importing each other.
package vacuumreport

// RemovableCutoff reads the heap summary's "removable cutoff: N, which was M XIDs old" line of a
// VACUUM VERBOSE report.
func RemovableCutoff(report string) (cutoff uint32, age int64, err error) {
	return 0, 0, nil
}

// FullXID widens a 32-bit transaction ID to the full one at or below next.
func FullXID(low uint32, next uint64) uint64 {
	return 0
}
