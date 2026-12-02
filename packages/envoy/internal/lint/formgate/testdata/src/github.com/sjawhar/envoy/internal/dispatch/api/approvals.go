// Package api holds the form gate's call sites, the writers that open an ask, and plants of each
// shape the deleted test's controls planted.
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

// queueApprovalReviews writes a person's review, beside its judgment of the documents.
func (s *server) queueApprovalReviews() error {
	if err := s.approvalDocuments(); err != nil {
		return err
	}
	return docs.QueueReview(docs.ReviewKindPerson) // allowed: the one api writer of a person's review, which formgate.ApprovalCallers names
}

// carryBreaksForm is the gate a carry asks.
func (s *server) carryBreaksForm() error { return s.approvalDocuments() }

// approvalDocuments judges each document an approval covers.
func (s *server) approvalDocuments() error { return s.refuseSpecForm() }

// prepareRestoration opens withdrawn asks again, twice, beside the form's judgment.
func (s *server) prepareRestoration(ids []string) {
	docs.WriteRestoredAsks(ids)
	_ = s.specFormOf()
	docs.WriteRestoredAsks(ids)
}

func (s *server) getArtifactSpecForm() error { return s.specFormOf() }

func (s *server) refuseSpecForm() error { return s.specFormOf() }

func (s *server) specFormOf() error { return nil }

func (s *server) renewApprovalAsk() {}
