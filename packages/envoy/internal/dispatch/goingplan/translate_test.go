package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

type planReadKey struct{}

func TestAPlanReadDoesNotBypassPersonLookup(t *testing.T) {
	t.Parallel()
	refused := Refusal{Reason: "the target does not exist or is not available to this person"}
	backend := errors.New("issue reference not visible to the person")
	for _, tc := range []struct {
		name, wantRead, wantChange string
		cause                      error
		safe, refusal              bool
	}{
		{
			name:       "authored refusal",
			cause:      refused,
			wantRead:   `read issue "DSP-17": the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch): read issue "DSP-17": the target does not exist or is not available to this person`,
			safe:       true,
			refusal:    true,
		},
		{
			name:       "backend error",
			cause:      backend,
			wantRead:   `read issue "DSP-17": issue reference not visible to the person`,
			wantChange: `change 2 (dispatch): read issue "DSP-17": issue reference not visible to the person`,
		},
		{
			name:       "upstream wrapper",
			cause:      fmt.Errorf("credential-canary: %w", refused),
			wantRead:   `read issue "DSP-17": credential-canary: the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch): read issue "DSP-17": credential-canary: the target does not exist or is not available to this person`,
			refusal:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookups := Lookups{
				Person: Holder{Kind: "user", ID: "owner@example.test"},
				Read: func(ctx context.Context, kind, name string) (json.RawMessage, error) {
					if ctx.Value(planReadKey{}) != t {
						t.Fatalf("%s lookup %q lost the caller's context", kind, name)
					}
					if kind != "issue" || name != "DSP-17" {
						t.Fatalf("unexpected person-bound %s lookup %q", kind, name)
					}
					return nil, tc.cause
				},
			}
			issue, err := readPlanIssue(context.WithValue(t.Context(), planReadKey{}, t), lookups, "DSP-17")
			if !errors.Is(err, tc.cause) || issue.Key != "" {
				t.Fatalf("denied target read %+v and error %v; want the lookup refusal and no issue", issue, err)
			}
			nested := changeError(2, "dispatch", err)
			if err.Error() != tc.wantRead || nested.Error() != tc.wantChange {
				t.Fatalf("read/change errors = %q / %q; want %q / %q", err.Error(), nested.Error(), tc.wantRead, tc.wantChange)
			}
			if errors.Unwrap(err) != tc.cause || errors.Unwrap(nested) != err || !errors.Is(nested, tc.cause) {
				t.Fatalf("read/change errors lost their causes: %v / %v", err, nested)
			}
			for _, checked := range []struct {
				err  error
				want string
			}{{err, tc.wantRead}, {nested, tc.wantChange}} {
				want := ""
				if tc.safe {
					want = checked.want
				}
				if text, safe := RefusalText(checked.err); text != want || safe != tc.safe {
					t.Fatalf("RefusalText = (%q, %v); want (%q, %v)", text, safe, want, tc.safe)
				}
				var bare Refusal
				if found := errors.As(checked.err, &bare); found != tc.refusal || (found && bare.Reason != "the target does not exist or is not available to this person") {
					t.Fatalf("bare refusal = %+v; want found=%v with the authored reason", bare, tc.refusal)
				}
			}
		})
	}
}

func TestARowOfABoundToolIsRefused(t *testing.T) {
	t.Parallel()
	row := Row{Tool: "dispatch_retired", Arguments: json.RawMessage(`{"ask":"ab12cd34"}`)}
	lookups := Lookups{Person: Holder{Kind: "user", ID: "owner@example.test"}}
	if _, err := Observe(t.Context(), lookups, row); err == nil {
		t.Error("a row of a bound tool was observed")
	}
	if calls, err := Translate(t.Context(), lookups, row); err == nil || len(calls) != 0 {
		t.Errorf("a row of a bound tool translated to %+v (%v)", calls, err)
	}
	if _, err := proposalInputs([]agentwire.PlanChange{{Tool: row.Tool, Arguments: row.Arguments}}); err == nil {
		t.Error("a proposal of a bound tool was taken")
	}
}
