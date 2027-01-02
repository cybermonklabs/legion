// Package commentcmd holds the comment commands of the Go dispatch and the hidden message leaves
// that run as today's commands do until INFRA-9373 release 1 serves every production replica:
// message, edit-message, delete-message and send-to-agent. A leaf sends only the steps of its tool's
// declaration, refuses bad input with exit 2 before any request, and prints the Recipients line of
// each write.
package commentcmd

import "github.com/sjawhar/envoy/internal/dispatchcli"

// Add registers the commands of this group with the frame.
func Add(r dispatchcli.Registrar) {
	addMessage(r)
	addEditMessage(r)
	addDeleteMessage(r)
	addSendToAgent(r)
	addCommentCreate(r)
	addCommentReply(r)
	addCommentResolve(r)
	addCommentReopen(r)
	addCommentAccept(r)
	addCommentReject(r)
	addCommentUpdate(r)
	addCommentDelete(r)
}
