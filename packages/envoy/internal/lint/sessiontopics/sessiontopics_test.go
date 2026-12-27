package sessiontopics_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/sessiontopics"
)

func TestOnlyTheGuardedBuilderMakesDirectAgentSubjects(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), sessiontopics.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/cmd/dispatch")
}
