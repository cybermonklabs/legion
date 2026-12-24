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

func (s *server) recordAnswer() error {
	if err := s.approvalDocuments(); err != nil {
		return err
	}
	return s.queueApprovalReviews()
}

func (s *server) recordReview() error {
	if err := s.approvalDocuments(); err != nil {
		return err
	}
	return s.queueApprovalReviews()
}

func (s *server) queueApprovalReviews() error {
	return docs.QueueReview(docs.ReviewKindPerson)
}

func (s *server) carryBreaksForm() error { return s.approvalDocuments() }

func (s *server) approvalDocuments() error { return s.refuseSpecForm() }

func (s *server) prepareRestoration(ids, requests []string) {
	docs.WriteRestoredAsks(ids)
	s.openRestoredRequests(requests)
}

func (s *server) openRestoredRequests(requests []string) {
	_ = s.specFormOf()
	docs.WriteRestoredAsks(requests)
}

func (s *server) getArtifactSpecForm() error { return s.specFormOf() }

func (s *server) refuseSpecForm() error { return s.specFormOf() }

func (s *server) specFormOf() error { return nil }

func (s *server) renewApprovalAsk() {}
