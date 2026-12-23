package api

import (
	"context"
	"net/http"
)

// keyedRereads names the reread of each keyed route whose declaration names none.
var keyedRereads = map[string]keyedReread{
	http.MethodPost + " /api/v1/messages/{id}/reply": (*server).rereadMessageReply,
}

// postCommentReply writes in a transaction on the request's context.
func (s *server) postCommentReply(w http.ResponseWriter, r *http.Request) {
	s.writeComment(r.Context())
}

// rereadCommentReply answers a repeat of a kept reply, the Reread its declaration names, with a
// bare write.
func (s *server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string) {
	_ = s.pool.Exec(r.Context(), "update comments set reread = true")
}

// rereadMessageReply answers a repeat of a kept message reply, which keyedRereads names, in a
// transaction on a context made from nothing.
func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string) {
	commit(s.pool.Begin(context.Background()))
}
