package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apidocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

type (
	approvalRequestInput = apidocuments.ApprovalRequestInput
	claimIssueInput      = apiissues.ClaimIssueInput
)

// Where the inputs live in the packages under api/, the two round-trip handlers are private methods
// of api/graph's Server, which package api cannot name. These two answer as graph's do, through
// core's exported answers, so that SkillScenariosRoundTrip still finds them on *server. A checkout
// that declares them on *server takes the split form, which places no such file.

func (s *server) postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input core.MarkdownRoundTripInput
	if !s.skillScenariosDecodeRoundTrip(w, r, core.MarkdownRoundTripLimit, core.ErrMarkdownRoundTripTooLarge, &input) {
		return
	}
	s.AnswerMarkdownRoundTrip(w, r, input)
}

func (s *server) postFileRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input core.FileRoundTripInput
	if !s.skillScenariosDecodeRoundTrip(w, r, core.FileRoundTripLimit, core.ErrFileRoundTripTooLarge, &input) {
		return
	}
	s.AnswerFileRoundTrip(w, r, input)
}

func (s *server) skillScenariosDecodeRoundTrip(w http.ResponseWriter, r *http.Request, limit int64, tooLarge *apicode.Refused, input any) bool {
	body, err := core.ReadJSONBodyAllowingNUL(r, input, limit, tooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	core.LogUndeclaredMembers(r, input, body)
	return true
}
