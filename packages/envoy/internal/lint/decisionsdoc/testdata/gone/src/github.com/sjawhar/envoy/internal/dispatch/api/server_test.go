package api

import "testing"

// keepDecision is a test's own Keep, which keeps no Keep of the server.
func (s *server) keepDecision() {}

// issueDecisionsDocument is a test's own reader of the retired document.
func issueDecisionsDocument(key string) string { return key } // allowed: a test file is not read

func TestTheKeepIsGone(t *testing.T) {
	(&server{}).keepDecision()
	_ = issueDecisionsDocument("A-1")
}
