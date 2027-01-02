// Package askcmd registers the leaves that open, reword, close, answer, reply to and follow
// Dispatch's asks, and the leaves that list open asks, a session's answers and a person's Inbox.
package askcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Add registers the ask, answer and inbox leaves.
func Add(r dispatchcli.Registrar) {
	ask := r.Group("ask", "Ask a person, and follow what they answer")
	answer := r.Group("answer", "Read the answers people gave this session")
	inbox := r.Group("inbox", "Read the Dispatch Inbox of the person you act for")
	addAskCreate(r, ask)
	addAskUpdate(r, ask)
	addAskResolve(r, ask)
	addAskAnswer(r, ask)
	addAskReply(r, ask)
	addAskFollow(r, ask)
	addAskUnfollow(r, ask)
	addAskList(r, ask)
	addAnswerList(r, answer)
	addInboxView(r, inbox)
}
