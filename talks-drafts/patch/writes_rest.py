E='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/'
B='internal/dispatch/'
T=B+'api/tests/'
class F:
    def __init__(s,p): s.p=E+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def save(s): open(s.p,'w').write(s.s)

f=F(B+'api/inbox/inbox_read.go')
f.rep('''committed. Its opening takes every lock up to step 5 and runs''','''committed. Its opening takes every lock up to step 4 and runs''')
f.rep('''// The order is the person's marks lock, then the owners of the threads, documents before issues,
// then the threads' projects, then the root of every Agent thread a dismissal writes a mark for,
// then the caller's rows, then the agent rows it writes.
// Mark all read takes neither step 3 nor step 5 because it writes no dismissal.
// An own Agent reply takes the person's marks lock, then its root in the write phase, then
// writes the individual reply read marks and no dismissal (conversationkit's WriteComment, api/core/sightkit/own_dismiss.go).
// An Agent thread has no issue or document owner to lock.
//
//  0. the advisory lock of the caller's marks
//     (core.LockPersonMarks, core.MarksBesideTheInbox);
''','''// The order is the person's marks lock, then the owners of the threads, documents before issues,
// then the threads' projects, then the root of every Agent thread it writes a mark on, then the
// caller's rows.
// An own Agent reply takes the person's marks lock, then its root in the write phase, then
// moves the time up to which the person read the thread and writes no dismissal (conversationkit's
// WriteComment, api/core/sightkit/own_dismiss.go).
// An Agent thread has no issue or document owner to lock.
//
//  0. the advisory lock of the caller's marks, exclusively (core.LockPersonMarks);
''')
f.rep('''//  3. the root comment of every Agent thread a dismissal writes a mark for, `for update`, in
//     ascending id order (inboxDismissLockAgentRoots, inbox_dismiss.go), which the version
//     check that follows reads each thread under (inboxDismissCheckAgentRoots) before the insert
//     writes any mark;
//  4. the caller's user_threads rows, `for no key update`, in ascending thread_id order
//     (marks.LockThreads), which the update that follows re-locks;
//  5. the caller's own user_agent_comment_thread_dismissed rows, `for no key update`, in ascending
//     comment_id order (inboxDismissLockAgentThreads, inbox_dismiss.go), which the insert
//     or the delete that follows re-locks;
//  6. the caller's dead user_agent_reply_read rows, `for no key update`, in ascending reply_id
//     order, which the delete that follows re-locks (pruneAgentReplies, state.go); the other
//     writer of that table, putUserAgentState, takes them in that order too.
//
''','''//  3. the root comment of every Agent thread it writes a mark on, `for update`, in ascending id
//     order (inboxDismissLockAgentRoots, inbox_dismiss.go). The version check of a dismissal
//     (inboxDismissCheckAgentRoots) and the statement that says how far a read goes
//     (inboxsql.ConversationReads) read each thread under it, so a reply that is stored at the
//     same time is unread;
//  4. the caller's user_threads rows, `for no key update`, in ascending thread_id order
//     (marks.LockThreads), which the update that follows re-locks. The row of an Agent thread
//     is not among them: whoever writes one holds step 0 or, as the trigger of a reply does, step 3.
//
// A server of the release before this one takes step 0 too, in shared mode for a dismissal, and
// then its own rows of user_agent_comment_thread_dismissed, whose trigger writes user_threads. The
// trigger of user_threads writes that table in the other order, so the two meet at step 0 alone.
//
''')
f.rep('''/api/v2/me/marks/{kind}/{id} take steps 0 to 5 once for all the marks the request names
// (writeMarksIn and lockMarkTargets, mark_writes.go): step 0 exclusively (core.MarksAlone), step 1
// exclusively where the request moves a thread's read mark, and step 2 with the projects of the
// issues and the asks it marks as well.
''','''/api/v2/me/marks/{kind}/{id} take steps 0 to 4 once for all the marks the request names
// (writeMarksIn and lockMarkTargets, mark_writes.go): step 1 exclusively where the request moves a
// thread's read mark, and step 2 with the projects of the issues and the asks it marks as well.
// PUT /api/v1/me/agents/{session_id}/state takes steps 0 and 3.
''')
f.rep('''// Two presses of this button by one person - two tabs, two devices, a narrowed press against an
// unfiltered one - take turns at step 2, since a row they share gives them a project they share.
// A press served by an earlier build takes its projects after its rows, so it meets a press of
// this build at the rows. Step 4 is for''','''// Two presses of this button by one person - two tabs, two devices, a narrowed press against an
// unfiltered one - take turns at step 0. Two presses of an earlier build take turns at step 2.
// A press served by an earlier build takes its projects after its rows, so it meets a press of
// this build at the rows. Step 4 is for''')
f.save()

f=F(B+'api/inbox/bridge_inbox_testhooks.go')
f.rep('const InboxDismissLockAgentThreadsForTest = inboxDismissLockAgentThreads\n\n','')
f.save()
f=F(B+'api/inbox/bridge_rest_testhooks.go')
f.rep('var LockInboxAgentThreadsForTest = lockInboxAgentThreads\n\n','')
f.save()

f=F(T+'inbox/inbox_dismiss_race_test.go')
f.rep('apiinbox.InboxDismissLockAgentThreadsForTest','apiinbox.InboxDismissLockAgentRootsForTest')
f.rep('TestAPersonsOwnAgentReplyAndADismissOfItsRootNeitherWaitsOnTheOther','TestAPersonsOwnAgentReplyAndADismissOfItsRootRunOneAfterTheOther')
before='func TestDismissLeavesAnAgentThreadWhoseOlderReplyCommitsAtItsRoot('
f.rep(before, open(__import__('os').path.dirname(__import__('os').path.abspath(__file__))+'/locks_order_test.go.txt').read().lstrip('\n')+'\n'+before)
f.save()
f=F(T+'inbox/inbox_read_test.go')
f.rep('core.LockPersonMarksForTest(ctx, tx, "alice", core.MarksAloneForTest)','core.LockPersonMarksForTest(ctx, tx, "alice")')
f.save()
f=F(T+'rest/lock_waits_test.go')
f.rep('''	marks := func(mode core.PersonMarksLockForTest) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error { return core.LockPersonMarksForTest(ctx, tx, login, mode) }
	}
''','''	marks := func(ctx context.Context, tx pgx.Tx) error { return core.LockPersonMarksForTest(ctx, tx, login) }
''')
f.rep('''	agentThreads := func(ctx context.Context, tx pgx.Tx) error {
		return inbox.LockInboxAgentThreadsForTest(ctx, tx, login, []string{post})
	}
''','')
f.rep('''		{Name: "a person's marks, exclusive (lockPersonMarks)", Hold: marks(core.MarksAloneForTest), Wait: marks(core.MarksAloneForTest)},
		{Name: "a person's marks, shared beside the Inbox (lockPersonMarks)", Hold: marks(core.MarksAloneForTest), Wait: marks(core.MarksBesideTheInboxForTest)},
''','''		{Name: "a person's marks (lockPersonMarks)", Hold: marks, Wait: marks},
''')
f.rep('''		{Name: "the caller's Agent thread dismissals (lockInboxAgentThreads)", Hold: agentThreads, Wait: agentThreads},
''','')
f.save()
