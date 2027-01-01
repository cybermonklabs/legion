//go:build testhooks

package routes_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestScratchRecordTheCases(t *testing.T) {
	t.Parallel()
	mounts := callerMounts(t)
	requests := callerRequests(t, mounts)
	run := &callerRun{capture: true}
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for _, server := range callerServers {
		world := newCallerReads(t, server, service, iap, callerQuiet)
		for _, mount := range mounts {
			if mount.at != nil && server.sends(mount) {
				run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
			}
		}
	}
	for _, mount := range callerTableOf(run.got).Mounts {
		line, err := json.Marshal(mount)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("SCRATCHROW %s", line)
	}
}
