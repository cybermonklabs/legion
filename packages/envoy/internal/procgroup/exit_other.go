//go:build !linux

package procgroup

// HoldExit holds nothing and answers false at once: this platform's wait cannot leave an exited
// child unreaped.
func HoldExit(int) bool { return false }
