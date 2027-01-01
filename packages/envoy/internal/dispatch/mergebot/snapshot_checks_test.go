package mergebot_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestWindowCheckFailuresOnlyReadTheMatchingHead(t *testing.T) {
	t.Parallel()
	ctx := mergebot.WithWindowCheckFailures(t.Context(), "acme/widgets", "head-old", []string{"lint"})
	if got := mergebot.WindowCheckFailuresAt(ctx, "ACME/Widgets", "head-old"); !slices.Equal(got, []string{"lint"}) {
		t.Fatalf("failures at the recorded head = %v, want lint", got)
	}
	if got := mergebot.WindowCheckFailuresAt(ctx, "acme/widgets", "head-new"); len(got) != 0 {
		t.Fatalf("failures at a different head = %v, want none", got)
	}
	if got := mergebot.WindowCheckFailuresAt(ctx, "acme/other", "head-old"); len(got) != 0 {
		t.Fatalf("failures at a different repository = %v, want none", got)
	}
}
