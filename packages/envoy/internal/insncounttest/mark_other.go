//go:build !linux

package insncounttest

// mark makes no mark: QEMU's user mode, and so the counter, runs Linux programs alone, and a
// window counted here finds no count in the log (readWindow) and fails its test.
func mark(window uint64, end uintptr) {}
