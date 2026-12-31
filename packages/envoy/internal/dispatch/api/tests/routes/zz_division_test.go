//go:build testhooks

package routes_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestNBPublic23(t *testing.T) {
	mounts, requests, want := sharedCallerParts(t)
	const row = "POST /api/v2/comments/{id}/replies"
	names := []string{"DELETE /api/v1/messages/{id}", "POST /api/v1/broadcasts", "PUT /api/v2/issues/{key}/workflow/import/continuation", "PUT /api/v2/settings/new-issue", row}
	lanes := [][]string{names, {row}}
	for _, name := range names[:4] {
		lanes = append(lanes, []string{name, row})
	}
	for _, lane := range lanes {
		t.Run(fmt.Sprint(lane), func(t *testing.T) {
			t.Parallel()
			run := &callerRun{want: want, held: map[callerRow]bool{},
				failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
			world := newCallerWrites(t, callerServer{public: true}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t))
			sent := []string{}
			for _, mount := range mounts {
				if !slices.Contains(lane, mount.Name()) {
					continue
				}
				sent = append(sent, mount.Name())
				t.Run(mount.Name(), func(t *testing.T) { run.Answers(t, world, mount, requests[mount.Name()](t, world, mount)) })
			}
			bad := 0
			for _, failures := range run.failures {
				for _, failure := range failures {
					bad++
					t.Errorf("NBRED %s", failure)
				}
			}
			t.Logf("NBLANE %v | %d red", sent, bad)
		})
	}
}
