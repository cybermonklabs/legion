//go:build testhooks

package workflow_test

import "testing"

// cshDecPassedOver makes the write while a settle passes over the waiting repository, after it
// stored its mark and before it commits (the head's AfterWait).
func cshDecPassedOver(path heldPath, write func(*testing.T, *heldRun)) (heldPath, func(*testing.T, *heldRun), func(*heldRun) bool) {
	path.whilePassedOver = write
	return path, func(*testing.T, *heldRun) {}, func(run *heldRun) bool { return run.wrotePassedOver }
}
