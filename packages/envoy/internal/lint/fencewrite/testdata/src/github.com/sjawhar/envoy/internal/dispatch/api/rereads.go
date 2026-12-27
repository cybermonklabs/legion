package api

import (
	"context"
	"net/http"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/messages/{id}/reply", Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).postCommentReply, WriteClass: scopeProject})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/reply", Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).postCommentReply, WriteClass: scopeProject})

// keyedRereads names the rereads of the two /api/v1 replies by their methods and patterns, as
// routes() puts them on the routes' rows; the comment reply's is no method.
var keyedRereads = map[string]keyedReread{
	http.MethodPost + " /api/v1/messages/{id}/reply": (*server).rereadMessageReply,
	http.MethodPost + " /api/v1/comments/{id}/reply": func(s *server, w http.ResponseWriter, r *http.Request, id string) {},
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

// rereadMessageReply answers a repeat of a kept /api/v1 message reply, which keyedRereads names,
// in a transaction on a context made from nothing.
func (s *server) rereadMessageReply(w http.ResponseWriter, r *http.Request, id string) {
	commit(s.pool.Begin(context.Background()))
}
