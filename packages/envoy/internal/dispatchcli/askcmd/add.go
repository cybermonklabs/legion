// Package askcmd registers the leaves that ask a person a question on an issue or a project
// document, reply in the thread of an ask and list the open asks.
package askcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Add registers the ask create, ask reply and ask list leaves.
func Add(r dispatchcli.Registrar) {
	ask := r.Group("ask", "Ask a person, and follow what they answer")
	addAskCreate(r, ask)
	addAskReply(r, ask)
	addAskList(r, ask)
}
