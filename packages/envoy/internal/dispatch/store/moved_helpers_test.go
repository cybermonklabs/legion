package store

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}
