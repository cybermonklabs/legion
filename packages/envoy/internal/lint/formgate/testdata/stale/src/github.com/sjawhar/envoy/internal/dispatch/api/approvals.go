// Package api holds every writer and caller the censuses name, and a NewSpecForm that no longer
// sets the gate.
package api

import "github.com/sjawhar/envoy/internal/dispatch/docs"

type server struct{}

func (s *server) requestApproval(exec func(string, ...any)) error {
	if err := s.refuseSpecForm(); err != nil {
		return err
	}
	s.openApprovalAsk(exec)
	s.renewApprovalAsk()
	return nil
}

func (s *server) queueApprovalReviews() error {
	if err := s.lockedApprovalDocuments(); err != nil {
		return err
	}
	return docs.QueueReview(docs.ReviewKindPerson)
}

func (s *server) carryBreaksForm() error { return s.lockedApprovalDocuments() }

func (s *server) approvalDocuments() error { return s.refuseSpecForm() }

func (s *server) lockedApprovalDocuments() error { return s.lockedRefuseSpecForm() }

func (s *server) judgeAskAnswer() error { return s.approvalDocuments() }

func (s *server) judgeApprovalRequest() error { return s.refuseSpecForm() }

func (s *server) prepareRestoration(ids, requests []string) {
	docs.WriteRestoredAsks(ids)
	s.openRestoredRequests(requests)
}

func (s *server) openRestoredRequests(requests []string) {
	_ = s.specFormOf()
	docs.WriteRestoredAsks(requests)
}

func (s *server) getArtifactSpecForm() error { return s.specFormOf() }

func (s *server) refuseSpecForm() error { return s.specFormUnder() }

func (s *server) lockedRefuseSpecForm() error { return s.specFormUnder() }

func (s *server) specFormUnder() error { return nil }

func (s *server) specFormOf() error { return nil }

func (s *server) renewApprovalAsk() {}
