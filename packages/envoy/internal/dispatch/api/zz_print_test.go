package api

import "testing"

// TestZZPrintWaitingCount prints GET /api/v1/me/asks/waiting-count's statement for a pod to time
// (not for merge).
func TestZZPrintWaitingCount(t *testing.T) {
	t.Logf("ZZWAIT\nZZSQL %s\nZZEND", inboxCountRowsOfCaller)
}
