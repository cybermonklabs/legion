//go:build testhooks

package legion_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// A step that an install overtakes runs again, with its refusal, unless the Legion fence refused it.
// The run that answers is the only one whose undeclared codes are reported.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestInWriteSchemaRunsAnOvertakenStepAgain(t *testing.T) {
	missing := core.Errorf(apicode.NotFound, "no such thing")
	stale := &legion.StaleEpochError{Project: "TEST", Epoch: 1, Fence: 2}
	named := core.Errorf(apicode.StaleEpoch, "the fence stands at epoch 2")
	for _, test := range []struct {
		name      string
		overtaken bool
		first     error
		held      *legion.StaleEpochError
		runs      int
		want      error
	}{
		{"an answer", false, nil, nil, 1, nil},
		{"an answer that an install overtakes", true, nil, nil, 2, nil},
		{"a refusal", false, missing, nil, 1, missing},
		{"a refusal that an install overtakes", true, missing, nil, 2, nil},
		{"the fence's refusal that an install overtakes", true, stale, nil, 1, stale},
		{"the fence's refusal by its code that an install overtakes", true, named, nil, 1, named},
		{"another refusal after the fence's that an install overtakes", true, missing, stale, 1, missing},
	} {
		t.Run(test.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			var reported []apicode.Code
			ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(t.Context(), &apirefusal.RoutePolicy{
				Route: "PUT /things",
				Hooks: apirefusal.PolicyHooks{Report: func(violation apirefusal.Violation) { reported = append(reported, violation.Code) }},
			}))
			ctx = context.WithValue(ctx, core.FencedWriteKey{}, &core.FencedWrite{Project: "TEST", Epoch: 1})
			s, stepped := &core.Server{}, 0
			s.Hooks.DecodedWriteStepped = func() {
				if stepped++; stepped == 1 && test.overtaken {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Errorf("install a schema during the step: %v", err)
					}
				}
			}
			runs := 0
			answer, err := core.InWriteSchema(ctx, s, func(ctx context.Context) (int, error) {
				runs++
				r := httptest.NewRequestWithContext(ctx, http.MethodPut, "/things", http.NoBody)
				if !core.DecodedWriteSchema(r) {
					t.Error("the step does not run under the write's schema")
				}
				core.WriteError(httptest.NewRecorder(), r, apicode.NotFound, "an undeclared code")
				if runs > 1 {
					return runs, nil
				}
				if test.held != nil {
					core.KeepFenceRefusal(ctx, test.held)
				}
				return runs, test.first
			})
			if runs != test.runs || stepped != runs || answer != runs || !errors.Is(err, test.want) {
				t.Errorf("%d runs, %d counted, the answer %d and the refusal %v, want %d runs and the last one's answer with %v",
					runs, stepped, answer, err, test.runs, test.want)
			}
			if want := []apicode.Code{apicode.NotFound}; !slices.Equal(reported, want) {
				t.Errorf("the undeclared codes reported are %v, want the last run's %v", reported, want)
			}
		})
	}
}

// A request that ends while an install overtakes its step answers that it ended, not the overtaken
// run's answer.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestInWriteSchemaAnswersARequestThatEndedWithItsEnd(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	ctx, end := context.WithCancel(t.Context())
	answer, err := core.InWriteSchema(ctx, &core.Server{}, func(context.Context) (int, error) {
		end()
		return 1, pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1))
	})
	if answer != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("the answer %d with %v, want none with %v", answer, err, context.Canceled)
	}
}
