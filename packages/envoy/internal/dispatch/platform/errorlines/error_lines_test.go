package errorlines

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRequestLoggerOverridesDirectOutput(t *testing.T) {
	t.Parallel()
	var request, direct bytes.Buffer
	queued := slog.New(slog.NewTextHandler(&request, nil))
	fallback := slog.New(slog.NewTextHandler(&direct, nil))
	ctx := WithLogger(t.Context(), queued)
	Logger(ctx, fallback).Error("dispatch: request failed", "error", "original cause")
	if got := request.String(); !strings.Contains(got, `level=ERROR msg="dispatch: request failed" error="original cause"`) {
		t.Errorf("the request logger wrote %q, want the unchanged cause line", got)
	}
	if got := direct.String(); got != "" {
		t.Errorf("the request wrote directly: %s", got)
	}
}

func TestWithoutRequestLoggerUsesDirectOutput(t *testing.T) {
	t.Parallel()
	var direct bytes.Buffer
	fallback := slog.New(slog.NewTextHandler(&direct, nil))
	Logger(t.Context(), fallback).Error("dispatch: background failed")
	if got := direct.String(); !strings.Contains(got, `level=ERROR msg="dispatch: background failed"`) {
		t.Errorf("the direct logger wrote %q, want the background line", got)
	}
}
