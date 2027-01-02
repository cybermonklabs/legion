import re,sys
B='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/'
class F:
    def __init__(s,p): s.p=B+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def cut(s,a,b,new):
        i=s.s.index(a); j=s.s.index(b,i); s.s=s.s[:i]+new+s.s[j:]; return s
    def save(s): open(s.p,'w').write(s.s)

# --- inboxsql: how far a read moves the time
p=B+'inbox/inboxsql/conversations.go'
s=open(p).read()
s=s.replace('package inboxsql\n','package inboxsql\n\nimport "github.com/sjawhar/envoy/internal/dispatch/access"\n',1)
s+='''
// ConversationReads selects how far the person $1 has read each conversation with an agent of roots, an expression of
// uuid[], as root_id, session_id and at. $2 is their raw actor id. It names only a conversation in which they read a later
// reply than before. shown is true of a reply that the request showed, and names it as the row reply and its conversation as
// the row root.
//
// at is the time of the last reply that the person saw before the first one that they missed. They missed a reply that the
// request did not show and that the list does not hold, where the conversation's own agent wrote it, or where it is hidden
// from viewer, which binds what the request may read. An older reply of a second agent that the request may read is passed
// over: the page shows it, and no write names it. So is a reply that the person may not read at their own sign-in. A statement
// of a person who sees every row names no viewer.
//
// The caller holds the first posts, in a statement before this one: a reply that is stored while it waits for them is missed.
func ConversationReads(roots, shown, viewer string) string {
	viewers, readable, missable := "", "", ""
	if viewer != "" {
		viewers = `
	person as materialized (select ` + access.RecordedPersonSQL("$1::text") + ` as arg),
	request as materialized (select ` + viewer + ` as arg),`
		readable = `
		  and ` + ReplyRead("reply", "root.session_id", "(select arg from person)")
		missable = ` or not ` + ReplyRead("reply", "root.session_id", "(select arg from request)")
	}
	return MyAgentMarks + viewers + `
	root as (
		select root.id, root.direct_session_id as session_id,
		       greatest(held.read_through, ` + agentMarkOf("root.direct_session_id") + `) as read_through
		from comments root
		left join user_threads held on held.login = $1 and held.thread_id = root.id
		where root.id = any(` + roots + `) and root.direct_session_id is not null and root.reply_to is null
		  and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1
	), written as (
		select root.id as root_id, root.session_id, reply.created_at,
		       not (` + shown + `) and not exists (
				select 1 from user_agent_reply_read listed
				where listed.login = $1 and listed.reply_id = reply.id
		       ) as unseen,
		       reply.author->>'id' = root.session_id` + missable + ` as missable
		from root join comments reply on reply.reply_to = root.id
		where reply.author->>'kind' = 'session'
		  and reply.created_at > coalesce(root.read_through, '-infinity'::timestamptz)` + readable + `
	), walked as (
		select root_id, session_id, created_at, unseen,
		       bool_or(unseen and missable) over (partition by root_id order by created_at) as missed
		from written
	)
	select root_id, session_id, max(created_at) as at from walked
	where not missed and not unseen
	group by root_id, session_id`
}
'''
open(p,'w').write(s)

# --- core: one lock of a person's marks
f=F('api/core/state.go')
f.cut('type personMarksLock int','const personMarksLockNamespace','')
f.cut('func LockPersonMarks','	if err := take(','''// LockPersonMarks takes the person's marks for this transaction alone. login is their canonical login.
func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string) error {
''')
f.rep('	if err := take(ctx, tx,','	if err := store.LockAdvisory(ctx, tx,')
f.save()

f=F('api/core/bridge_rest_testhooks.go')
f.rep('const MarksBesideTheInboxForTest = MarksBesideTheInbox\n\n','')
f.rep('type PersonMarksLockForTest = personMarksLock\n\n','')
f.save()
f=F('api/core/bridge_shared_testhooks.go')
f.rep('const MarksAloneForTest = MarksAlone\n\n','')
f.save()

# --- the person's own reply
f=F('api/core/conversationkit/own_dismiss.go')
f.rep('core.LockPersonMarks(ctx, tx, login, core.MarksBesideTheInbox)','core.LockPersonMarks(ctx, tx, login)')
f.save()
f=F('api/core/sightkit/own_dismiss.go')
f.rep('''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
''','''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
''')
i=f.s.index('func OwnAgentReplyMarks')
f.s=f.s[:i]+'''// OwnAgentReplyMarks marks the replies under the post $4, a conversation of the person $1 with an agent, as read where the
// request of the person's own reply may read them. $2 is their raw actor id, and $3 is null.
func OwnAgentReplyMarks(viewer string) string {
	shown := "true"
	if viewer != "" {
		shown = inboxsql.ReplyRead("reply", "root.session_id", viewer)
	}
	return marks.ReadConversationsSQL(inboxsql.ConversationReads(
		`array(select c.id from comments c where c.id = $4 and `+inboxsql.MyAgentRootFilter("c")+`)`, shown, viewer))
}
'''
f.save()

# --- dismissals
f=F('api/inbox/inbox_dismiss.go')
f.cut('const (\n	inboxDismissMarkAgentThreads = `','type inboxDismissRows struct','')
f.rep('''	replyThreads     string
	agentThreads     string
	agentByID        string
	markThreads      string
	markAgentThreads string
	through          *string
	restore          bool
''','''	replyThreads string
	agentThreads string
	agentByID    string
	markThreads  string
	through      *string
	restore      bool
''')
f.rep('''		replyThreads:     inboxDismissReplyThreads,
		agentThreads:     inboxDismissAgentThreads,
		agentByID:        inboxDismissAgentByID,
		markThreads:      inboxDismissMarkThreads,
		markAgentThreads: inboxDismissMarkAgentThreads,
		through:          input.DismissThrough,
''','''		replyThreads: inboxDismissReplyThreads,
		agentThreads: inboxDismissAgentThreads,
		agentByID:    inboxDismissAgentByID,
		markThreads:  inboxDismissMarkThreads,
		through:      input.DismissThrough,
''')
f.rep('''		plan.markAgentThreads = inboxRestoreAgentThreadRows
''','')
f.rep('''		sessions, roots, inserted, err := s.dismissInboxAgentThreads(ctx, tx, login, plan, read)
''','''		sessions, roots, inserted, err := dismissInboxAgentThreads(ctx, tx, actor, plan, read, credential)
''')
f.cut('	replies, sessions := read.replies[:0], read.sessions[:0]','func (s *Server) dismissInboxAgentThreads(','''	read.replies = slices.DeleteFunc(read.replies, func(reply string) bool {
		_, kept := keep[read.roots[reply]]
		return !kept
	})
}

''')
i=f.s.index('func (s *Server) dismissInboxAgentThreads(')
f.s=f.s[:i]+'''func dismissInboxAgentThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, plan inboxDismissPlan, read inboxReadThreads, credential []byte,
) ([]string, int, int, error) {
	login := model.CanonicalLogin(actor.ID)
	sessions := map[string]struct{}{}
	if plan.restore {
		restored, err := marks.RestoreConversations(ctx, tx, login, plan.through, read.agentRoots)
		if err != nil {
			return nil, 0, 0, err
		}
		for _, root := range restored {
			sessions[read.rootSessions[root]] = struct{}{}
		}
		return slices.Sorted(maps.Keys(sessions)), len(restored), 0, nil
	}
	changed, err := marks.DismissConversations(ctx, tx, login, plan.through, read.agentRoots)
	if err != nil {
		return nil, 0, 0, err
	}
	dismissed := 0
	for _, conversation := range changed {
		sessions[read.rootSessions[conversation.Root]] = struct{}{}
		if conversation.Newly {
			dismissed++
		}
	}
	moved, err := readConversations(ctx, tx, actor, read.replies, credential)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, session := range moved {
		sessions[session] = struct{}{}
	}
	return slices.Sorted(maps.Keys(sessions)), len(changed), dismissed, nil
}
'''
f.rep('''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
''','''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
''')
f.save()

# --- mark-all
f=F('api/inbox/inbox_read.go')
f.cut('const inboxReadMarkAgentReplies = `','const inboxReadStatementTimeout','''var inboxReadConversations = marks.ReadConversationsSQL(inboxsql.ConversationReads(
	`array(select shown.reply_to from comments shown where shown.id = any($3::uuid[]))`, `reply.id = any($3::uuid[])`, access.ResolveArgumentSQL("$4")))

// readConversations marks the replies, which the request showed the person, as read, and answers the agent of each
// conversation whose time moved, once for each. The caller holds the first posts of their conversations (lockInboxAgentRoots).
func readConversations(ctx context.Context, tx pgx.Tx, actor model.Actor, replies []string, credential []byte) ([]string, error) {
	if len(replies) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, inboxReadConversations, model.CanonicalLogin(actor.ID), actor.ID, replies, credential)
	if err != nil {
		return nil, fmt.Errorf("mark the replies of agents as read: %w", err)
	}
	var sessions []string
	var root, session string
	if _, err := pgx.ForEachRow(rows, []any{&root, &session}, func() error {
		sessions = append(sessions, session)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("mark the replies of agents as read: %w", err)
	}
	return sessions, nil
}

''')
f.rep('''	sessions      []string
	replies       []string
''','''	replies       []string
''')
f.cut('		sessions, roots, err := s.markInboxReadAgentReplies(','	return s.commitInboxMarks(ctx, tx, marked, events)','''		sessions, err := readConversations(ctx, tx, actor, read.replies, scope.credential)
		if err != nil {
			return 0, nil, time.Time{}, err
		}
		marked += len(sessions)
		slices.Sort(sessions)
		for _, session := range slices.Compact(sessions) {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
''')
f.rep('core.LockPersonMarks(ctx, tx, login, core.MarksBesideTheInbox)','core.LockPersonMarks(ctx, tx, login)')
f.cut('		if dismissal != nil && !dismissal.restore {','	if err != nil {\n		return inboxReadThreads{}, nil, err','''		if err := lockInboxAgentRoots(ctx, tx, found.agentRoots); err != nil {
			return err
		}
		return lockInboxThreads(ctx, tx, login, *found)
	})
''')
f.rep('	ctx context.Context, login string, through *string, dismissal *inboxDismissPlan,\n','	ctx context.Context, login string, through *string,\n')
f.rep('s.beginInboxMarks(ctx, login, &readThrough, nil, func','s.beginInboxMarks(ctx, login, &readThrough, func')
f.rep('''	sessions := map[string]string{}
	var root, session, newest string
''','''	var root, session, newest string
''')
f.rep('''			read.roots[reply] = root
			sessions[reply] = session
''','''			read.roots[reply] = root
''')
f.rep('''	slices.Sort(read.replies)
	read.sessions = make([]string, 0, len(read.replies))
	for _, reply := range read.replies {
		read.sessions = append(read.sessions, sessions[reply])
	}
	return nil
''','''	slices.Sort(read.replies)
	return nil
''')
i=f.s.index('func (s *Server) markInboxReadAgentReplies(')
f.s=f.s[:i].rstrip('\n')+'\n'
f.rep('''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
''','''	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
''')
f.save()
f=F('api/inbox/inbox_dismiss.go')
f.rep('s.beginInboxMarks(ctx, login, plan.through, &plan, func','s.beginInboxMarks(ctx, login, plan.through, func')
f.save()

# --- PATCH marks
f=F('api/inbox/mark_writes.go')
f.rep('''	read             []string
	issues, asks     []string
''','''	read             []string
	readReplies      []string
	issues, asks     []string
''')
f.rep('core.LockPersonMarks(ctx, tx, login, core.MarksAlone)','core.LockPersonMarks(ctx, tx, login)')
f.rep('''	dismiss, restore markPass
	ownersAlone      bool
''','''	dismiss, restore markPass
	conversations    []string
	ownersAlone      bool
''')
f.rep('''	return markTargets{
		threads: threads, projects: append(projects, threads.threadProjects()...),
''','''	answered, err := conversationsOfReplies(ctx, tx, login, dismissals.readReplies)
	if err != nil {
		return markTargets{}, err
	}
	return markTargets{
		threads: threads, projects: append(projects, threads.threadProjects()...),
		conversations: slices.Concat(dismiss.read.agentRoots, restore.read.agentRoots, answered),
''')
f.rep('lockInboxAgentRoots(ctx, tx, found.dismiss.read.agentRoots)','lockInboxAgentRoots(ctx, tx, found.conversations)')
f.rep('''	if err := lockInboxThreads(ctx, tx, login, found.threads); err != nil {
		return err
	}
	return lockInboxAgentThreads(ctx, tx, login, slices.Concat(found.dismiss.read.agentRoots, found.restore.read.agentRoots))
''','''	return lockInboxThreads(ctx, tx, login, found.threads)
''')
f.save()

# --- PUT the state of an agent
f=F('api/inbox/state.go')
f.rep('''		return core.LockPersonMarks(ctx, tx, model.CanonicalLogin(actor.ID), core.MarksAlone)
''','''		login := model.CanonicalLogin(actor.ID)
		if err := core.LockPersonMarks(ctx, tx, login); err != nil {
			return err
		}
		conversations, err := conversationsOfReplies(ctx, tx, login, write.readReplies)
		if err != nil {
			return err
		}
		return lockInboxAgentRoots(ctx, tx, conversations)
''')
f.cut('	if len(readReplies) > 0 {\n		inserted, err := tx.Exec','	return announce, nil','''	if len(readReplies) > 0 {
		credential, err := core.CredentialArgumentIn(ctx)
		if err != nil {
			return false, err
		}
		moved, err := readConversations(ctx, tx, actor, readReplies, credential)
		if err != nil {
			return false, err
		}
		announce = announce || len(moved) > 0
	}
''')
f.cut('const (\n	agentReplyIsCovered','type UserAgentState struct','''func conversationsOfReplies(ctx context.Context, tx pgx.Tx, login string, replies []string) ([]string, error) {
	if len(replies) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		select distinct root.id::text from comments reply join comments root on root.id = reply.reply_to
		where reply.id = any($2::uuid[]) and root.author->>'kind' = 'user' and lower(root.author->>'id') = $1
	`, login, replies)
	if err != nil {
		return nil, fmt.Errorf("read the conversations of the replies: %w", err)
	}
	conversations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the conversations of the replies: %w", err)
	}
	return conversations, nil
}

''')
f.save()

f=F('api/inbox/mark_write_plans.go')
f.rep('''		dismissals.cutoffs = append(dismissals.cutoffs, parsed.clearedBefore, parsed.readThrough)
''','''		dismissals.cutoffs = append(dismissals.cutoffs, parsed.clearedBefore, parsed.readThrough)
		dismissals.readReplies = append(dismissals.readReplies, parsed.readReplies...)
''')
f.save()
