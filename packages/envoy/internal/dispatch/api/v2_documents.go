package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) requestArtifactApprovalV2(w http.ResponseWriter, r *http.Request) {
	document, err := core.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	written := s.askRoutes().NewWritten(r)
	status, answer, answered := (&documents.Server{Server: s.Server}).RequestApproval(w, r, core.V2Body[documents.ApprovalRequestInput](r), &document, written.ReadBack)
	if !answered {
		return
	}
	reply := documents.ApprovalRequestV2{
		ArtifactID: answer.ArtifactID, Version: answer.Version, Approval: answer.Approval,
		Coverage: answer.Coverage, CoverageUnread: answer.CoverageUnread,
	}
	if answer.Ask != nil {
		ask, err := written.Row(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		reply.Ask = &ask
	}
	routing.WriteJSON(w, status, reply)
}
