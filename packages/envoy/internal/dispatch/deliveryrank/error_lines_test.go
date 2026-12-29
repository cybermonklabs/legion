package deliveryrank

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestARequestKeepsTheDeliveryRankReadFailureOffTheDirectLogger(t *testing.T) {
	direct, requests := &logtest.Buffer{}, &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(direct, nil))
	ctx := errorlines.WithLogger(context.Background(), slog.New(slog.NewTextHandler(requests, nil)))
	cause := errors.New("the rank read's cause")
	if err := readFailure(ctx, "read the rank fixture", cause); err == nil || err.Error() != "read the rank fixture: database read failed" {
		t.Fatalf("readFailure = %v", err)
	}
	if got := requests.String(); !strings.Contains(got, `level=ERROR msg="dispatch: read the rank fixture" error="the rank read's cause"`) {
		t.Errorf("the request's ERROR writer has no unchanged cause line: %s", got)
	}
	if got := direct.String(); got != "" {
		t.Errorf("a request wrote its cause directly: %s", got)
	}
	_ = readFailure(context.Background(), "read the background rank fixture", cause)
	if got := direct.String(); !strings.Contains(got, `msg="dispatch: read the background rank fixture"`) {
		t.Errorf("the background read lost its direct line: %s", got)
	}
}
