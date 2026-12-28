package api

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
)

type server struct{}

type apiError struct{}

// blockBoundError words the answer of the shared check.
func blockBoundError(err error) *apiError { return nil }

// The request types: a comment's body, an edit's body sent as a pointer, a broadcast's body
// promoted from an embedded struct, a note's body named under tag options, the arms of an ask's
// state, which carry no body, a field named Body in Go and reason in JSON, and a body that is no
// string.
type (
	commentInput struct {
		Body string `json:"body"`
	}
	editCommentInput struct {
		Body *string `json:"body"`
	}
	message struct {
		Body string `json:"body"`
	}
	broadcastInput struct{ message }
	noteInput      struct {
		Body string `json:"body,omitempty"`
	}
	answerInput struct {
		Text string `json:"text"`
	}
	resolveInput struct {
		Reason string `json:"reason"`
	}
	reasonInput struct {
		Body string `json:"reason"`
	}
	listInput struct {
		Body []string `json:"body"`
	}
)

// postComment checks its body itself.
func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	if err := blockBoundError(itemblocks.Check("body", r.FormValue("body"))); err != nil { // allowed: the shared check, worded by the shared helper
		return
	}
}

// postMessage checks its body through a helper.
func (s *server) postMessage(w http.ResponseWriter, r *http.Request) {
	_ = s.validate(r.FormValue("body")) // allowed: the check stands on the route's path, in a helper of api
}

func (s *server) validate(body string) *apiError {
	answer := blockBoundError(itemblocks.Check("body", body))
	return answer
}

// editComment is the plant: a keyed route's handler that takes a body and checks nothing.
func (s *server) editComment(w http.ResponseWriter, r *http.Request) {
	_ = r.FormValue("body")
}

// postBroadcast checks its body in a function literal it hands a call.
func (s *server) postBroadcast(w http.ResponseWriter, r *http.Request) {
	s.inTransaction(func() error { // allowed: a function literal handed to a call is walked
		_ = blockBoundError(itemblocks.Check("body", r.FormValue("body")))
		return nil
	})
}

func (s *server) inTransaction(write func() error) { _ = write() }

// putAskState takes the arms of an ask's state, which carry no body.
func (s *server) putAskState(w http.ResponseWriter, r *http.Request) {} // allowed: no arm carries a body string

// putMark takes a note, an arm of the package-level marks, and checks nothing.
func (s *server) putMark(w http.ResponseWriter, r *http.Request) {}

func (s *server) postReason(w http.ResponseWriter, r *http.Request) {} // allowed: a field named Body in Go and reason in JSON is no body

func (s *server) postList(w http.ResponseWriter, r *http.Request) {} // allowed: a body that is no string is no body string

func (s *server) postAsk(w http.ResponseWriter, r *http.Request) {} // allowed: its declaration exempts the route

// postExemptReason takes a request whose body string is none (reasonInput) and checks nothing:
// its declaration's exemption is not judged, since the rule judges no such route.
func (s *server) postExemptReason(w http.ResponseWriter, r *http.Request) {}

// putExemptMark takes a body string and checks nothing, and its declaration exempts it: a PUT row
// of both versions, keyed at /api/v2 alone, whose /api/v1 mount the server does not key.
func (s *server) putExemptMark(w http.ResponseWriter, r *http.Request) {}

// postHandoff checks its body, though its declaration states an exemption.
func (s *server) postHandoff(w http.ResponseWriter, r *http.Request) {
	_ = blockBoundError(itemblocks.Check("body", r.FormValue("body")))
}

func (s *server) getComments(w http.ResponseWriter, r *http.Request) {} // allowed: a GET is no keyed route

func (s *server) deleteDraft(w http.ResponseWriter, r *http.Request) {} // allowed: a row of the INFRA-979 tree is no keyed route

// seed is a test hook's handler, whose POST the server keys as every POST.
func (s *server) seed(w http.ResponseWriter, r *http.Request) {}

// hooks holds the body check a handler calls through a field.
var hooks = struct{ check func(string) *apiError }{check: checkBody}

func checkBody(body string) *apiError { return blockBoundError(itemblocks.Check("body", body)) }

// postNote checks its body through the function a field holds.
func (s *server) postNote(w http.ResponseWriter, r *http.Request) {
	_ = hooks.check(r.FormValue("body")) // allowed: a call through a field reaches the function stored there
}

// postWording words a refusal of its own beside a check it does not hand the helper: neither is
// the shared check.
func (s *server) postWording(w http.ResponseWriter, r *http.Request) {
	_ = itemblocks.Check("body", r.FormValue("body"))
	_ = blockBoundError(errors.New("refused"))
}

func (s *server) postPin(w http.ResponseWriter, r *http.Request) {} // allowed: a keyed route that takes no body at all carries no body string

func (s *server) postRank(w http.ResponseWriter, r *http.Request) {} // allowed: a route declared with NoRequestKey is no keyed route, though its body carries a body string
