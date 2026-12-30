package refs

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	owned := len(p.recipients) == 0 || conversations.CheckSession == nil || conversations.CheckSession(ctx) == nil
	return p.ResolveWithOwnership(ctx, conversations, owned)
}

// ResolveWithOwnership uses ownership already captured by the caller's database read.
func (p Prepared[T]) ResolveWithOwnership(ctx context.Context, conversations Conversations, owned bool) T {
	if len(p.recipients) == 0 || !owned {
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

func conversationSQL(seed, id, session, ownerDenied string) (threads, columns string) {
	participates := func(alias string) string {
		return alias + `.in_reply_to is not null and ` + alias + `.author->>'kind' = 'session' and ` + alias + `.author->>'id' = ` + session
	}
	seedReply, parentReply, parentAuthor := "false", "false", ""
	if session != "" {
		seedReply, parentReply, parentAuthor = participates("d"), participates("m"), ", author"
	}
	threads = `conversation_up(candidate, node, issue_key, target, in_reply_to, own_reply) as (
			select d.id, d.id, d.issue_key, d.target, d.in_reply_to, ` + seedReply + ` from (` + seed + `) d
			union
			select u.candidate, m.id, m.issue_key, m.target, m.in_reply_to, ` + parentReply + `
			from conversation_up u
			cross join lateral (
				select id, issue_key, target, in_reply_to` + parentAuthor + ` from messages where id = u.in_reply_to limit 1
			) m
		), conversation_root as (
			select candidate,
			       (min(node::text) filter (where in_reply_to is null))::uuid as node,
			       min(issue_key) filter (where in_reply_to is null) as issue_key,
			       min(target) filter (where in_reply_to is null) as target,
			       bool_or(own_reply) as own_reply
			from conversation_up group by candidate having bool_or(in_reply_to is null)
		), conversation_evidence as materialized (
			select jsonb_object_agg(candidate::text, jsonb_build_object('issue', issue_key, 'target', target, 'root', node)) as by_id
			from conversation_root
		)`
	root := `((select by_id from conversation_evidence) -> (` + id + `)::text)`
	columns = `, ` + root + `->>'issue'`
	if session == "" {
		return threads, columns + `, null::text, false`
	}
	threads += `, known_participants as (
			select distinct node as root from conversation_root where issue_key is null and own_reply
		), undecided_roots as materialized (
			select distinct r.node from conversation_root r
			where r.issue_key is null and r.target is distinct from ('session:' || ` + session + `)
			  and not (` + ownerDenied + `)
			  and not exists (select 1 from known_participants k where k.root = r.node)
		), own_reply_up(node, in_reply_to) as (
			select m.id, m.in_reply_to from messages m
			where exists (select 1 from undecided_roots) and ` + participates("m") + `
			union
			select parent.id, parent.in_reply_to from own_reply_up u
			cross join lateral (
				select id, in_reply_to from messages where id = u.in_reply_to limit 1
			) parent
		), conversation_participation as (
			select jsonb_object_agg(root::text, true) as by_root from (
				select root from known_participants
				union
				select r.node from undecided_roots r join own_reply_up u
					on u.node = r.node and u.in_reply_to is null
			) replied
		)`
	replied := `coalesce((select by_root from conversation_participation) ? (` + root + `->>'root'), false)`
	return threads, columns + `, ` + root + `->>'target', ` + replied
}

// MessageThreadRoots reads the actual roots of the named messages in one statement.
func MessageThreadRoots(ctx context.Context, q store.Queryer, ids []string) (map[string]string, error) {
	walk, _ := conversationSQL(`select id, issue_key, target, in_reply_to from messages where id = any($1::text[]::uuid[])`, "id", "", "false")
	rows, err := q.Query(ctx, `with recursive `+walk+`
		select candidate::text, node::text from conversation_root`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roots := make(map[string]string, len(ids))
	for rows.Next() {
		var id, root string
		if err := rows.Scan(&id, &root); err != nil {
			return nil, err
		}
		roots[id] = root
	}
	return roots, rows.Err()
}
