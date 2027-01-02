//go:build testhooks

package legion_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestAWriteRunsAgainUnderTheSchemaThatOvertookIt: where an install overtakes a run that has committed nothing, the step
// runs once more under the installed schema, and that run's value is the answer. Where the step returned an error and the
// Legion fence had refused a part of the run, the write ends after that run with the fence's refusal, whether an install
// came or not. A refusal that the step passes over, and returns no error for, changes nothing.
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
		{name: "the step passes over the fence's refusal", fenced: true, runs: 1},
		{name: "the step passes over the fence's refusal and an install comes", fenced: true, overtaken: true, runs: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			ctx := context.WithValue(t.Context(), core.FencedWriteKey{}, &core.FencedWrite{Project: "ACME", Epoch: 1})
			first := pmdoc.ServedSchema().Serial()
			var under []uint64
			made, err := core.UnderWriteSchema(ctx, &core.Server{}, func(ctx context.Context) (int, error) {
				_, schema, err := docs.JudgeUnderSchema(ctx, func(pmdoc.Schema) (struct{}, error) { return struct{}{}, nil })
				if err != nil {
					t.Fatal(err)
				}
				under = append(under, schema.Serial())
				if len(under) == 1 && tc.fenced {
					core.KeepFenceRefusal(ctx, stale)
				}
				if len(under) == 1 && tc.overtaken {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Fatal(err)
					}
				}
				return len(under), tc.failure
			})
			if !errors.Is(err, tc.wantsError) || len(under) != tc.runs || made != tc.runs {
				t.Errorf("the write answers %d and %v after %d runs, want %d, %v and %d runs", made, err, len(under), tc.runs, tc.wantsError, tc.runs)
			}
			if installed := pmdoc.ServedSchema().Serial(); under[0] != first || len(under) > 1 && (under[1] == first || under[1] != installed) {
				t.Errorf("the runs were under the schemas %d, want the first under %d and a second under the installed %d", under, first, installed)
			}
		})
	}
}
