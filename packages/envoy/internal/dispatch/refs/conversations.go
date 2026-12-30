package refs

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Conversations defines which message threads one request may read. A thread belongs to
// the issue of its root. For a direct thread, the caller needs person scope or a session
// that received the root, replied in the thread, or replaced the root's recipient.
type Conversations struct {
	Every        bool
	Session      string
	SessionOwner string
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
	threads, columns, _ = conversationSQLWithLimits(seed, id, session, 0, 0)
	return threads, columns
}

func conversationSQLWithLimits(seed, id, session string, ancestorLimit, replyLimit int) (threads, columns, exhausted string) {
	seedAuthor, nextAuthor, innerAuthor := "", "", ""
	if replyLimit > 0 {
		seedAuthor, nextAuthor, innerAuthor = ", d.author", ", m.author", ", author"
	}
	// Each parent lookup uses the message key. The scalar projection below builds
	// one map for the statement so that returning a row never scans the walk again.
	threads = `conversation_up as (
			select d.id as candidate, d.id as node, d.issue_key, d.target, d.in_reply_to` + seedAuthor + ` from (` + seed + `) d
			union
			select u.candidate, m.id, m.issue_key, m.target, m.in_reply_to` + nextAuthor + `
			from conversation_up u
			cross join lateral (
				select id, issue_key, target, in_reply_to` + innerAuthor + ` from messages where id = u.in_reply_to limit 1
			) m
		)`
	ancestors, ancestorScan, ancestorExhausted := conversationWalkLimit("conversation_up", ancestorLimit)
	threads += ancestorScan + `,
		conversation_root as (select candidate, node, issue_key, target from ` + ancestors + ` where in_reply_to is null),
		conversation_evidence as (
			select jsonb_object_agg(candidate::text, jsonb_build_object('issue', issue_key, 'target', target, 'root', node)) as by_id
			from conversation_root
		)`
	root := `((select by_id from conversation_evidence) -> (` + id + `)::text)`
	exhausted = `(` + ancestorExhausted + ` and (` + root + `->>'root') is null)`
	columns = `, ` + root + `->>'issue'`
	if session == "" {
		return threads, columns + `, null::text, false`, exhausted
	}
	// Candidates in the same direct thread share the same participation evidence.
	// Start with each distinct root and visit its replies using the reply index.
	replyRoots, knownParticipants := `r.issue_key is null`, ""
	if replyLimit > 0 {
		threads += `, known_participants as (
				select distinct r.node as root from ` + ancestors + ` u join conversation_root r using (candidate)
				where u.in_reply_to is not null and u.author->>'kind' = 'session' and u.author->>'id' = ` + session + `
			)`
		replyRoots += ` and r.target is distinct from ('session:' || ` + session + `)
			and not exists (select 1 from known_participants k where k.root = r.node)`
		knownParticipants = ` union select root from known_participants`
	}
	threads += `, conversation_replies as (
			select distinct r.node as root, r.node, null::jsonb as author from conversation_root r where ` + replyRoots + `
			union all
			select t.root, reply.id, reply.author
			from conversation_replies t
			cross join lateral (
				select id, author from messages where in_reply_to = t.node offset 0
			) reply
		)`
	replies, replyScan, replyExhausted := conversationWalkLimit("conversation_replies", replyLimit)
	threads += replyScan + `,
		conversation_participation as (
			select jsonb_object_agg(root::text, true) as by_root
			from (
				select distinct root from ` + replies + `
				where author->>'kind' = 'session' and author->>'id' = ` + session + knownParticipants + `
			) replied
		)`
	replied := `coalesce((select by_root from conversation_participation) ? (` + root + `->>'root'), false)`
	if replyLimit > 0 {
		exhausted += ` or (` + replyExhausted + ` and (` + root + `->>'root') is not null
			and (` + root + `->>'issue') is null and (` + root + `->>'target') is distinct from ('session:' || ` + session + `)
			and not ` + replied + `)`
	}
	return threads, columns + `, ` + root + `->>'target', ` + replied, exhausted
}

func conversationWalkLimit(walk string, limit int) (read, cte, exhausted string) {
	if limit == 0 {
		return walk, "", "false"
	}
	read = walk + "_read"
	cte = `, ` + read + ` as materialized (select * from ` + walk + ` limit ` + strconv.Itoa(limit+1) + `)`
	exhausted = `(select count(*) from ` + read + `) > ` + strconv.Itoa(limit)
	return read, cte, exhausted
}
