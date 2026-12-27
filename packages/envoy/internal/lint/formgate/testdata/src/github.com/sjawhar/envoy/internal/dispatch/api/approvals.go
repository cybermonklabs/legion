// Package api holds the form gate's call sites, the writers that open an ask, and a plant of each
// shape the rule reports.
package api

import "github.com/sjawhar/envoy/internal/dispatch/docs"

type server struct{}

// requestApproval opens or hands back an approval request, beside the form's judgment.
func (s *server) requestApproval(exec func(string, ...any)) error {
	if err := s.refuseSpecForm(); err != nil { // allowed: a call formgate.ApprovalCallers names
		return err
	}
	s.openApprovalAsk(exec)
	s.renewApprovalAsk()
	return nil
}

func (s *server) takeParentApproval() error {
	if err := s.lockedRefuseSpecForm(); err != nil {
		return err
	}
	return docs.QueueReview(docs.ReviewKindParentOwner)
}

// queueApprovalReviews writes a person's review, beside its judgment of the documents.
func (s *server) queueApprovalReviews() error {
	if err := s.lockedApprovalDocuments(); err != nil {
		return err
	}
	return docs.QueueReview(docs.ReviewKindPerson) // allowed: the one api writer of a person's review, which formgate.ApprovalCallers names
}

// carryBreaksForm is the gate a carry asks.
func (s *server) carryBreaksForm() error { return s.lockedApprovalDocuments() }

// approvalDocuments judges each document an approval covers.
func (s *server) approvalDocuments() error { return s.refuseSpecForm() }

// lockedApprovalDocuments is approvalDocuments with each root's list locked before it is read,
// for a writer.
func (s *server) lockedApprovalDocuments() error { return s.lockedRefuseSpecForm() }

// judgeAskAnswer and judgeApprovalRequest are the capability check's judges of an answer and of
// an approval request, which judge as the writes do, on a read-only transaction.
func (s *server) judgeAskAnswer() error { return s.approvalDocuments() }

func (s *server) judgeApprovalRequest() error { return s.refuseSpecForm() }

// prepareRestoration opens withdrawn asks that are no approval request again, and hands the
// requests to openRestoredRequests.
func (s *server) prepareRestoration(ids, requests []string) {
	docs.WriteRestoredAsks(ids)
	s.openRestoredRequests(requests)
}

// openRestoredRequests opens withdrawn approval requests again, beside the form's judgment.
func (s *server) openRestoredRequests(requests []string) {
	_ = s.specFormOf()
	docs.WriteRestoredAsks(requests)
}

func (s *server) getArtifactSpecForm() error { return s.specFormOf() }

func (s *server) refuseSpecForm() error { return s.specFormOf() }

func (s *server) lockedRefuseSpecForm() error { return s.lockedSpecFormOf() }

func (s *server) lockedSpecFormOf() error { return nil }

func (s *server) specFormOf() error { return nil }

func (s *server) renewApprovalAsk() {}
