package newidentity_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/newidentity"
)

func TestTheMarginIsFanoutsOwn(t *testing.T) {
	t.Parallel()
	if newidentity.Margin != look.LossMargin {
		t.Fatalf("a store counts as whole until %s before its first lost message, and fan-out counts it so until %s before", newidentity.Margin, look.LossMargin)
	}
}
