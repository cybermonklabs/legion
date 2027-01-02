// Package commentcmd holds the comment leaves of the Go dispatch: comment create, reply, update,
// delete, resolve, reopen, follow, unfollow, suggest, accept and reject, and follower list. It also
// keeps today's message commands running as they run today, hidden from help, until Dispatch stores
// every post as a comment: message, edit-message, delete-message and send-to-agent.
package commentcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

type leaf func() (*cobra.Command, dispatchcli.Command)

// Add registers the comment leaves under the groups comment and follower, and the four message
// commands of today at the root, hidden.
func Add(r dispatchcli.Registrar) {
	comment := r.Group("comment", "Write, answer and settle comments and suggestions.")
	for _, l := range []leaf{
		commentCreate, commentReply, commentUpdate, commentDelete, commentResolve, commentReopen,
		commentFollow, commentUnfollow, commentSuggest, commentAccept, commentReject,
	} {
		cmd, c := l()
		r.Add(comment, cmd, c)
	}
	follower := r.Group("follower", "List the sessions that follow a comment thread or an issue.")
	cmd, c := followerList()
	r.Add(follower, cmd, c)
	for _, l := range []leaf{message, editMessage, deleteMessage, sendToAgent} {
		cmd, c := l()
		cmd.Hidden = true
		r.Add(r.Root(), cmd, c)
	}
}
