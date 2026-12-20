package api // want `^decisionsdoc: api declares no keepDecision, the Keep a person gives a decision node: TestNoReadReachesTheDecisionsDocument \(cmd/dispatch/document_gone_test\.go\) drives it across a release$`

type server struct{}

// keepDecisionNode is a helper of the Keep, under another name.
func (s *server) keepDecisionNode() {} // allowed: another name keeps nothing
