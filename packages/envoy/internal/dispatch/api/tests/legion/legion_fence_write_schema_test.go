//go:build testhooks

package legion_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestAWriteRunsAgainUnderTheSchemaThatOvertookIt: where an install overtakes a run that has committed nothing, the step
// runs once more and that run's value is the answer. Where the Legion fence refused the run, the write ends after it with
// the fence's refusal, whatever error the step returned and whether an install came or not.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAWriteRunsAgainUnderTheSchemaThatOvertookIt(t *testing.T) {
	failed := errors.New("the step's own error")
	stale := &legion.StaleEpochError{Project: "ACME", Epoch: 1, Fence: 2}
	for _, tc := range []struct {
		name                string
		overtaken, fenced   bool
		failure, wantsError error
		runs                int
	}{
		{name: "nothing overtakes it", runs: 1},
		{name: "an install overtakes the first run", overtaken: true, runs: 2},
		{name: "the step fails", failure: failed, wantsError: failed, runs: 1},
		{name: "the fence refuses it", fenced: true, failure: failed, wantsError: stale, runs: 1},
		{name: "the fence refuses it and an install comes", fenced: true, overtaken: true, failure: failed, wantsError: stale, runs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			ctx := context.WithValue(t.Context(), core.FencedWriteKey{}, &core.FencedWrite{Project: "ACME", Epoch: 1})
			runs := 0
			made, err := core.UnderWriteSchema(ctx, &core.Server{}, func(ctx context.Context) (int, error) {
				runs++
				if runs == 1 && tc.fenced {
					core.KeepFenceRefusal(ctx, stale)
				}
				if runs == 1 && tc.overtaken {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Fatal(err)
					}
				}
				return runs, tc.failure
			})
			if !errors.Is(err, tc.wantsError) || runs != tc.runs || made != tc.runs {
				t.Errorf("the write answers %d and %v after %d runs, want %d, %v and %d runs", made, err, runs, tc.runs, tc.wantsError, tc.runs)
			}
		})
	}
}
