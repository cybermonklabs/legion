package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

var (
	notDeletableRefusal = apicode.Refusal{Condition: apicode.DocumentNotDeletable, Code: apicode.ArtifactNotDeletable}
)

func (s *server) requestArtifactApprovalV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	written := s.askRoutes().NewWritten(r)
	status, answer, answered := (&documents.Server{Server: s.Server}).RequestApproval(w, r, core.V2Body[documents.ApprovalRequestInput](r), written.ReadBack)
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
	core.WriteJSON(w, status, reply)
}
