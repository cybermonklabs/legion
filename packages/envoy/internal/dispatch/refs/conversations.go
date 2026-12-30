package refs

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Conversations defines which message threads one request may read. A thread belongs to
// the issue of its root. For a direct thread, the caller needs person scope or a session
// that received the root, replied in the thread, or replaced the root's recipient.
type Conversations struct {
	Every        bool
	Session      string
	CheckSession func(context.Context) error
	Replaced     func(context.Context, string) (bool, error)
}

type conversationsKey struct{}

// WithConversations binds conversations to the reads of the graph made with ctx.
func WithConversations(ctx context.Context, conversations Conversations) context.Context {
	return context.WithValue(ctx, conversationsKey{}, conversations)
}

// ConversationsOf returns the message conversation access bound to ctx.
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

// NeedsSession reports whether the conversation's root requires a participating session.
func (c Conversations) NeedsSession(rootIssue *string) bool {
	return rootIssue == nil && !c.Every
}

type conversationRecipient struct {
	session bool
	target  string
}

func (r conversationRecipient) allowed(allowed map[conversationRecipient]bool) bool {
	return r == (conversationRecipient{}) || allowed[r]
}

func (c Conversations) rootAdmission(rootIssue, rootTarget *string, replied bool) (conversationRecipient, bool) {
	switch {
	case !c.NeedsSession(rootIssue):
		return conversationRecipient{}, true
	case c.Session == "":
		return conversationRecipient{}, false
	case replied || rootTarget != nil && *rootTarget == "session:"+c.Session:
		return conversationRecipient{session: c.CheckSession != nil}, true
	case rootTarget != nil && *rootTarget != "" && c.Replaced != nil:
		return conversationRecipient{session: true, target: *rootTarget}, true
	default:
		return conversationRecipient{}, false
	}
}

// ReadRoot applies the graph's conversation admission and reports successor access separately.
func (c Conversations) ReadRoot(ctx context.Context, rootIssue, rootTarget *string, replied bool) (reads, replaced bool, err error) {
	recipient, found := c.rootAdmission(rootIssue, rootTarget, replied)
	if !found {
		return false, false, nil
	}
	if recipient.session && c.CheckSession != nil {
		if err := c.CheckSession(ctx); err != nil {
			return false, false, err
		}
	}
	if recipient.target == "" {
		return true, false, nil
	}
	replaced, err = c.Replaced(ctx, recipient.target)
	return replaced, replaced, err
}

// Prepared holds the SQL result and can complete it after the caller releases its transaction.
type Prepared[T any] struct {
	recipients []conversationRecipient
	finish     func(map[conversationRecipient]bool) T
}

func (p Prepared[T]) complete(allowed map[conversationRecipient]bool) T {
	return p.finish(allowed)
}

// Resolve checks a participating session's ownership and resolves successors after the SQL phase.
func (p Prepared[T]) Resolve(ctx context.Context, conversations Conversations) T {
	if len(p.recipients) == 0 || conversations.CheckSession != nil && conversations.CheckSession(ctx) != nil {
		return p.complete(nil)
	}
	allowed := make(map[conversationRecipient]bool, len(p.recipients))
	var successors []conversationRecipient
	for _, recipient := range p.recipients {
		if recipient.target == "" {
			allowed[recipient] = true
		} else if conversations.Replaced != nil {
			successors = append(successors, recipient)
		}
	}
	if len(successors) == 1 {
		recipient := successors[0]
		replaced, err := conversations.Replaced(ctx, recipient.target)
		allowed[recipient] = err == nil && replaced
	} else if len(successors) > 1 {
		jobs := make(chan conversationRecipient)
		var workers sync.WaitGroup
		var mu sync.Mutex
		for range min(8, len(successors)) {
			workers.Go(func() {
				for recipient := range jobs {
					replaced, err := conversations.Replaced(ctx, recipient.target)
					mu.Lock()
					allowed[recipient] = err == nil && replaced
					mu.Unlock()
				}
			})
		}
		for _, recipient := range successors {
			jobs <- recipient
		}
		close(jobs)
		workers.Wait()
	}
	return p.complete(allowed)
}

type recipientSet map[conversationRecipient]struct{}

func (s *recipientSet) add(recipient conversationRecipient) {
	if recipient != (conversationRecipient{}) {
		if *s == nil {
			*s = make(recipientSet)
		}
		(*s)[recipient] = struct{}{}
	}
}

func prepared[T any](recipients recipientSet, finish func(map[conversationRecipient]bool) T) Prepared[T] {
	return Prepared[T]{recipients: slices.Collect(maps.Keys(recipients)), finish: finish}
}

func conversationSQL(seed, id, session string) (threads, columns string) {
	threads = `conversation_up as (
			select d.id as candidate, d.id as node, d.issue_key, d.target, d.in_reply_to from (` + seed + `) d
			union
			select u.candidate, m.id, m.issue_key, m.target, m.in_reply_to
			from conversation_up u join messages m on m.id = u.in_reply_to
		),
		conversation_root as (select candidate, node, issue_key, target from conversation_up where in_reply_to is null)`
	root := ` from conversation_root where candidate = ` + id
	columns = `, (select issue_key` + root + `)`
	if session == "" {
		return threads, columns + `, null::text, false`
	}
	threads += `, conversation_replies as (
			select r.candidate, m.id as node from conversation_root r join messages m on m.in_reply_to = r.node
			where r.issue_key is null
			union
			select t.candidate, m.id from conversation_replies t join messages m on m.in_reply_to = t.node
		)`
	return threads, columns + `, (select target` + root + `),
		       exists (
		         select 1 from conversation_replies conversation_thread
		         join messages conversation_reply on conversation_reply.id = conversation_thread.node
		         where conversation_thread.candidate = ` + id + ` and conversation_reply.author->>'kind' = 'session'
		           and conversation_reply.author->>'id' = ` + session + `
		       )`
}
