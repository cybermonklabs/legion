package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestLoneCRFallbackStillNeedsTheBodyReaderCopy(t *testing.T) {
	t.Parallel()
	const body = "a\r::x\r\r:::ask{#b1}\rWhich one?\r\r- A: first\r- B: second\r:::\r"
	legacy, err := pmdoc.Parse(body)
	if err != nil || pmdoc.HoldsAskBlock(legacy) {
		t.Fatalf("legacy read is not the expected accepted tree without an ask: %v", err)
	}
	if _, err := pmdoc.Parse(strings.ReplaceAll(body, "\r", "\n")); err == nil {
		t.Fatal("line-feed reading must refuse the leaf directive")
	}
	var decision, lineFeedDecision *DecisionBlock
	lineFeedErr := Check(t.Context(), nil, "body", strings.ReplaceAll(body, "\r", "\n"))
	err = Check(t.Context(), nil, "body", body)
	if !errors.As(lineFeedErr, &lineFeedDecision) || !errors.As(err, &decision) ||
		decision.Position != lineFeedDecision.Position || decision.Type != lineFeedDecision.Type {
		t.Fatalf("body check = %v, want the line-feed decision %v", err, lineFeedErr)
	}
	t.Logf("raw Parse accepts without an ask, LF Parse refuses, Check finds %+v", decision)
}
