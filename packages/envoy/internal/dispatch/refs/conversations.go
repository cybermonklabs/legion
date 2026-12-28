package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Conversations is what one request's caller reads of the direct conversations, the threads of
// messages on no issue, under the rule GET /api/v1/messages/{id} reads one by. A caller that holds
// the person scope reads every one (Every). Any other caller reads one only as the session it names
// (Session): the session the thread's first message was sent to, a session that wrote a reply
// anywhere in the thread, or a session that replaced the session the first message was sent to,
// which only the Envoy listener can say (Replaced, asked with the first message's target; an error
// reads as no). A caller that names no session reads none, and so does the zero value.
//
// A route binds its request's Conversations to the request's context (WithConversations). A read of
// the graph for any reader but the server's own (model.ServerViewer) resolves a message on no issue
// only when the Conversations bound to its context read the message's thread, and leaves out every
// other as it leaves out a node its reader may not read: an edge to it is omitted, and a target that
// names it is gone. A short id names one only when its Viewer's Conversations read it (ResolvePrefix).
type Conversations struct {
	Every    bool
	Session  string
	Replaced func(ctx context.Context, target string) (bool, error)
}

type conversationsKey struct{}

// WithConversations binds conversations to the reads of the graph made with ctx.
func WithConversations(ctx context.Context, conversations Conversations) context.Context {
	return context.WithValue(ctx, conversationsKey{}, conversations)
}

// ConversationsOf is the Conversations bound to ctx (WithConversations), or the zero value, which
// reads no direct conversation, when none is bound.
func ConversationsOf(ctx context.Context) Conversations {
	conversations, _ := ctx.Value(conversationsKey{}).(Conversations)
	return conversations
}

func conversationsReadBy(ctx context.Context, who model.Actor) (Conversations, bool) {
	if who.Viewer != nil && who.Viewer.All {
		return Conversations{}, false
	}
	conversations := ConversationsOf(ctx)
	return conversations, !conversations.Every
}

func (c Conversations) admits(rootTarget *string, replied bool) (reads, ask bool) {
	switch {
	case c.Every:
		return true, false
	case c.Session == "":
		return false, false
	case replied || rootTarget != nil && *rootTarget == "session:"+c.Session:
		return true, false
	}
	return false, rootTarget != nil && c.Replaced != nil
}

func (c Conversations) replacedEach(ctx context.Context, targets map[string]bool) {
	for target := range targets {
		replaced, err := c.Replaced(ctx, target)
		targets[target] = err == nil && replaced
	}
}

func conversationThreads(seed string) string {
	return `conversation_up as (
			select d.id as candidate, d.id as node, d.target, d.in_reply_to from (` + seed + `) d
			union all
			select u.candidate, m.id, m.target, m.in_reply_to from conversation_up u join messages m on m.id = u.in_reply_to
		),
		conversation_root as (select candidate, node, target from conversation_up where in_reply_to is null),
		conversation_replies as (
			select r.candidate, m.id as node from conversation_root r join messages m on m.in_reply_to = r.node
			union all
			select t.candidate, m.id from conversation_replies t join messages m on m.in_reply_to = t.node
		)`
}

func conversationColumns(id, session string) string {
	return `(select conversation_first.target from conversation_root conversation_first where conversation_first.candidate = ` + id + `),
		       exists (
		         select 1 from conversation_replies conversation_thread
		         join messages conversation_reply on conversation_reply.id = conversation_thread.node
		         where conversation_thread.candidate = ` + id + ` and conversation_reply.author->>'kind' = 'session'
		           and conversation_reply.author->>'id' = ` + session + `
		       )`
}
