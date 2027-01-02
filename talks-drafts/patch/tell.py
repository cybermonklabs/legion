import os
R='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/'
p=R+'packages/envoy/ARCHITECTURE.md'; s=open(p).read()
def rep(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
rep("because a trigger does that (`user_agent_thread_dismissed_clear`).","because a trigger does that (`user_agent_comment_thread_dismissed_clear`).")
rep('''A row without `project_key` is a conversation with an agent: the column is `not null`, so the schema refuses such a row, and the rules below let a later schema permit it.
''','''A row without `project_key` is a conversation with an agent, which `agent_session_id` names: a constraint permits exactly one of the two columns in a row.
''')
rep('''  The end of a snooze deletes a row that gives no part, and leaves in any other what the person read and dismissed, and its `version`.
''','''  The end of a snooze deletes a row that gives no part, and leaves in any other what the person read and dismissed, and its `version`.

- A conversation with an agent has a row in `user_threads` only from the first mark of its person on.
  So each list of conversations starts from their first posts, and reads the marks as one set (`inboxsql.ConversationMarks`).
  The row holds the dismissal, and in `read_through` the time up to which the person read the replies.
  A reply is unread while it is later than that time and than the person's time on the agent, and `user_agent_reply_read` does not name it (`inboxsql.UnreadReply`).
  A read moves the time forward, to the last reply that the person saw before the first one that they missed (`inboxsql.ConversationReads`).
  They missed an unread reply of the conversation's own agent that the request did not show, and a reply of any agent that they may read and the credential of the request may not.
  So a credential that sees less than its person marks no reply as read that it hid.
  A reply that is stored with an earlier time moves the time back to just before it, by a trigger, and is unread.
  Each later reply that the person had read stays read, because `user_agent_reply_read` names it.
''')
rep('''- What Dispatch answers about one agent (`/agents/{session_id}`, in `internal/dispatch/api`) to a reader who may not see it''','''- Each write of a conversation's marks takes the lock of the person alone, and then locks the first posts.
  A reply locks its first post too, so a write reads either none of it or the whole of it.
  A build that does not know these rows takes the lock of the person shared and then a row of `user_agent_comment_thread_dismissed`, so the two builds never wait for each other in a circle.
  For such a build, triggers keep that table equal to `user_threads` in both directions, and put each reply up to `read_through` into `user_agent_reply_read`.
  No program of this release names that table, so it can go once production cannot return to such a build.
  `user_agent_reply_read` stays: no program writes it, and each read of what is unread asks it.

- What Dispatch answers about one agent (`/agents/{session_id}`, in `internal/dispatch/api`) to a reader who may not see it''')
open(p,'w').write(s)
p=R+'packages/envoy/.changes/unreleased/INFRA-10516-conversation-marks-Changed-20270102-080000.yaml'
open(p,'w').write('''kind: Changed
body: |-
  One row of `user_threads` holds how far a person read a conversation with an agent and whether they
  dismissed it. Before, the dismissal had a table of its own, and each read reply a row in another.
  A reply that a person reads after one that they have not seen stays unread until they have seen both,
  and so does a reply that the credential of a request hides from them. A dismissal, a restore and a
  read of one person run one after the other. A server of the release before can run beside this one:
  triggers keep the marks of both equal.
time: 2027-01-02T08:00:00Z
custom:
    Issue: INFRA-10516
''')
