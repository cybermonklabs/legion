package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const TestAgentHeader = "Dispatch-Test-Agent"

func (s *server) requestHarnessTestAgent(r *http.Request) (string, error) {
	name := strings.TrimSpace(r.Header.Get(TestAgentHeader))
	if name == "" {
		return "", nil
	}
	if !s.deps.TestHooksEnabled || s.deps.HarnessSessions == nil {
		return "", errorf(apicode.TestModelRefused, "%s requires the configured test harness and DISPATCH_TEST_HOOKS=1", TestAgentHeader)
	}
	body, ok := s.deps.TestHarnessAgents[name]
	if !ok {
		return "", errorf(apicode.TestModelRefused, "%s does not name an allowed test agent", TestAgentHeader)
	}
	return body, nil
}
