package api

import (
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/journal/journaltest"
)

// Tests alone make journaltest's clock and sink.
var _, _ = journaltest.Clock(), journaltest.Sink(nil)

// fileNamer is the one stepNamer, which names a step by writing a file.
type fileNamer struct{}

func (fileNamer) stepName() string {
	_ = os.WriteFile("steps.names", nil, 0o600)
	return "file"
}
