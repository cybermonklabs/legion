package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

// TestZZPrintWaitingCount prints GET /api/v1/me/asks/waiting-count's statement and the viewer
// read for a pod to time (not for merge).
func TestZZPrintWaitingCount(t *testing.T) {
	t.Logf("ZZWAIT\nZZSQL %s\nZZEND", inboxCountRowsOfCaller)
	t.Logf("ZZVIEWER\nZZSQL %s\nZZEND", access.VisibleProjectsSQL)
}
