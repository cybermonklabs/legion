import sys
E='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/'
B='internal/dispatch/'
T=B+'api/tests/'
class F:
    def __init__(s,p): s.p=E+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def save(s): open(s.p,'w').write(s.s)

F(B+'store/storetest/listseed/listseed.go').rep('''	insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at)
	select $2::text, md5($1::text || 'root/' || i)::uuid, $4::timestamptz + i * interval '2 minutes' + interval '10 minutes'
	from generate_series(0, $3::int - 1) i`''','''	insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
	select $2::text, root.id, 'comment', root.direct_session_id, root.created_at, $4::timestamptz + i * interval '2 minutes' + interval '10 minutes'
	from generate_series(0, $3::int - 1) i join comments root on root.id = md5($1::text || 'root/' || i)::uuid`''').save()

F(B+'api/apitest/inbox_dismiss_race.go').rep('''		select max(dismissed_at) from user_agent_comment_thread_dismissed where login = $1 and comment_id = $2
''','''		select max(dismissed_at) from user_threads where login = $1 and thread_id = $2 and agent_session_id is not null
''').save()

F(T+'inbox/inbox_dismiss_race_test.go').rep('''				for _, dismissal := range []string{
					`update user_threads set dismissed_at = $1 where login = 'alice' and thread_id = $2`,
					`update user_agent_comment_thread_dismissed set dismissed_at = $1 where login = 'alice' and comment_id = $2`,
				} {
					thread := seed.First
					if strings.Contains(dismissal, "agent") {
						thread = seed.Agent
					}
					if _, err := held.Exec(context.Background(), dismissal, newer, thread); err != nil {
						t.Fatalf("dismiss the thread %s again: %v", thread, err)
					}
				}
''','''				for _, thread := range []string{seed.First, seed.Agent} {
					if changed, err := held.Exec(context.Background(), `update user_threads set dismissed_at = $1 where login = 'alice' and thread_id = $2`,
						newer, thread); err != nil || changed.RowsAffected() != 1 {
						t.Fatalf("dismiss the thread %s again: %v %v", thread, changed, err)
					}
				}
''').save()

F(T+'inbox/inbox_dismiss_test.go').rep('''		select count(*) from user_agent_comment_thread_dismissed where login = 'alice' and comment_id = $1
''','''		select count(*) from user_threads where login = 'alice' and thread_id = $1 and agent_session_id = 's1' and dismissed_at is not null
''').rep('''// user_agent_thread_dismissed_clear for an Agent thread''','''// user_agent_comment_thread_dismissed_clear for an Agent thread''').save()

F(T+'inbox/inbox_dismissed_narrowing_test.go').rep('''		), threads as (
			update user_threads u set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind <> 'agent' and u.login = $1 and u.thread_id = o.id
			returning 1
		), roots as (
			update user_agent_comment_thread_dismissed d set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind = 'agent' and d.login = $1 and d.comment_id = o.id
			returning 1
		)
		select (select count(*) from threads) + (select count(*) from roots), (select count(*) from roots)
''','''		), threads as (
			update user_threads u set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and u.login = $1 and u.thread_id = o.id
			returning u.agent_session_id
		)
		select count(*), count(agent_session_id) from threads
''').rep('''	select dismissed_at as at, kind, thread_id as id from user_threads
	where login = $1 and dismissed_at is not null
	union all
	select dismissed_at, 'agent', comment_id from user_agent_comment_thread_dismissed where login = $1`''','''	select dismissed_at as at, case when agent_session_id is null then kind else 'agent' end as kind, thread_id as id from user_threads
	where login = $1 and dismissed_at is not null`''').rep('''			where login = $1 and dismissed_at is not null
			order by dismissed_at, thread_id limit $2''','''			where login = $1 and dismissed_at is not null and agent_session_id is null
			order by dismissed_at, thread_id limit $2''').save()

F(T+'inbox/inbox_dismissed_scale_seed_test.go').rep('''		{"dismissed Reply threads", `select count(*) from user_threads where login = $1 and dismissed_at is not null`,''','''		{"dismissed Reply threads", `select count(*) from user_threads where login = $1 and agent_session_id is null and dismissed_at is not null`,''').rep('''`select count(*) from user_agent_thread_dismissed where login = $1`''','''`select count(*) from user_threads where login = $1 and agent_session_id is not null and dismissed_at is not null`''').save()

F(T+'inbox/marks_page_test.go').rep('''		`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('alice', '`+message+`', '2026-01-06T00:00:00Z')`,
''','''		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values
			('alice', '`+message+`', 'comment', 'ses-a', '2026-01-05T00:00:00Z', '2026-01-06T00:00:00Z')`,
''').save()

F(T+'inbox/seen_marks_and_threads_test.go').rep('''				select d::text as mark from user_agent_comment_thread_dismissed d where d.login = $1 and d.comment_id = any($2::uuid[])
''','''				select d::text as mark from user_threads d where d.login = $1 and d.thread_id = any($2::uuid[])
''').rep('''	"user_threads", "user_agent_comment_thread_dismissed", "user_ask_snooze",''','''	"user_threads", "user_ask_snooze",''').save()

F(T+'inbox/thread_parts_test.go').rep('''`select count(*) from user_agent_comment_thread_dismissed where login = $1 and comment_id = $2`''','''`select count(dismissed_at) from user_threads where login = $1 and thread_id = $2`''').save()

F(T+'asks/own_dismiss_test.go').rep('''			select concat(login, ':', id, ':', dismissed_at, ':', written_by) from (
				select login, thread_id as id, dismissed_at, xmin::text as written_by from user_threads
				where dismissed_at is not null and thread_id <> $1
				union all
				select login, comment_id, dismissed_at, xmin::text from user_agent_comment_thread_dismissed
				where comment_id <> $2
			) marks order by login, id
''','''			select concat(login, ':', thread_id, ':', dismissed_at, ':', xmin) from user_threads
			where dismissed_at is not null and thread_id not in ($1, $2) order by login, thread_id
''').save()

f=F(T+'conversations/replies_plan_test.go')
f.s=f.s.replace('"user_agent_comment_thread_dismissed_login_dismissed_at", "user_agent_comment_thread_dismissed"','"user_threads_conversations", "user_threads"')
f.rep('''			`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at)
				select case n % 50 when 0 then 'alice' else 'person-' || n % 50 end, gen_random_uuid(),
				       timestamptz '2026-10-01' + n * interval '1 hour'
				from generate_series(1, 2000) n`,
			`analyze user_agent_comment_thread_dismissed`,
''','''			`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				select case n % 50 when 0 then 'alice' else 'person-' || n % 50 end, gen_random_uuid(), 'comment', 's1',
				       timestamptz '2026-10-01', timestamptz '2026-10-01' + n * interval '1 hour'
				from generate_series(1, 2000) n`,
			`analyze user_threads`,
''')
f.rep('const agentIndex = "user_agent_comment_thread_dismissed_login_dismissed_at"','const agentIndex = "user_threads_conversations"')
f.rep('inbox.MyAgentDismissedForwardQueryForTest(nil), "user_agent_comment_thread_dismissed", "comment_id",','inbox.MyAgentDismissedForwardQueryForTest(nil), "user_threads", "thread_id",')
f.rep('inbox.InboxRestoreAgentThreadsForTest, "user_agent_comment_thread_dismissed", "", agentIndex,','inbox.InboxRestoreAgentThreadsForTest, "user_threads", "", agentIndex,')
f.rep('''user_threads_dismissed_covering,
			user_agent_comment_thread_dismissed_login_dismissed_at`)''','''user_threads_dismissed_covering,
			user_threads_conversations`)''')
f.save()

F(T+'rest/lock_waits_test.go').rep('''		insert into user_threads (login, thread_id, kind, project_key, read_through) values ($1, $2::uuid, 'message', 'WAIT', now())
	`, login, post); err != nil {
		t.Fatalf("write the caller's Inbox row of the post's conversation: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($2::uuid, $1, now())
	`, login, post); err != nil {
		t.Fatalf("write the caller's dismissal of the post's conversation: %v", err)
''','''		insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ($1, $2::uuid, 'comment', 'ses_lock_waits', now(), now())
	`, login, post); err != nil {
		t.Fatalf("write the caller's dismissal of the post's conversation: %v", err)
''').save()

F(T+'rest/moved_posts_inbox_test.go').rep('''// conversation's dismissal on the comment side (user_agent_comment_thread_dismissed): a
''','''// conversation's dismissal in the person's own rows (user_threads): a
''').rep('''`insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1, 'alice', now())`, begun''','''`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values ('alice', $1, 'comment', 's1', now(), now())`, begun''').save()

f=F(T+'sight/sight_begun_conversations_test.go')
f.s=f.s.replace('marks("user_agent_comment_thread_dismissed", "comment_id", ','marks("user_threads", "dismissed_at is not null and thread_id", ')
f.rep('`delete from user_agent_comment_thread_dismissed where comment_id = any($1::uuid[])`','`update user_threads set dismissed_at = null where thread_id = any($1::uuid[])`')
f.rep('''`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select $1, unnest($2::uuid[]), now() on conflict do nothing`,''','''`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
			select $1, id, 'comment', direct_session_id, created_at, now() from comments where id = any($2::uuid[])
			on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at`,''')
f.save()

f=F(T+'sight/sight_conversation_replies_test.go')
f.rep('''		for _, table := range []string{"user_agent_reply_read", "user_agent_comment_thread_dismissed", "user_agent_read"} {
			apitest.SeedExec(t, f.Rig.Database, "forget the marks of "+owner.login, `delete from `+table+` where login = $1`, model.CanonicalLogin(owner.login))
''','''		for _, rows := range []string{"user_agent_reply_read where", "user_threads where agent_session_id is not null and", "user_agent_read where"} {
			apitest.SeedExec(t, f.Rig.Database, "forget the marks of "+owner.login, `delete from `+rows+` login = $1`, model.CanonicalLogin(owner.login))
''')
f.rep('''				`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ($1, $2, $3)`,
''','''				`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
				select $1, id, 'comment', direct_session_id, created_at, $3 from comments where id = $2`,
''')
f.rep('''`delete from user_agent_comment_thread_dismissed where login = $1 and comment_id = $2`''','''`update user_threads set dismissed_at = null where login = $1 and thread_id = $2`''')
f.save()

f=F(T+'sight/sight_every_kind_test.go')
f.rep('''	'conversations', (select jsonb_agg(comment_id order by comment_id) from user_agent_comment_thread_dismissed where login = $1),
''','')
f.rep('''				with replies as (delete from user_agent_reply_read where login = $1), conversations as (delete from user_agent_comment_thread_dismissed where login = $1),
''','''				with replies as (delete from user_agent_reply_read where login = $1), conversations as (delete from user_threads where login = $1 and agent_session_id is not null),
''')
f.rep('''with conversation as (insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ($1, $2::uuid, now() - interval '1 hour'))''','''with conversation as (insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
						select $1, id, 'comment', direct_session_id, created_at, now() - interval '1 hour' from comments where id = $2::uuid)''')
f.save()

F('cmd/dispatch-seed/inbox_reader.go').rep('''where login = $1 and dismissed_at is null),''','''where login = $1 and project_key is not null and dismissed_at is null),''').rep('''where login = $1 and dismissed_at is not null),''','''where login = $1 and project_key is not null and dismissed_at is not null),''').rep('''(select count(*) from user_threads where login <> $1)''','''(select count(*) from user_threads where login <> $1 and project_key is not null)''').save()
F('loadtest/lists_test.go').rep('''`select count(*) from user_threads where login = $1 and kind = 'comment'`''','''`select count(*) from user_threads where login = $1 and project_key is not null`''').rep('''`select count(*) from user_agent_comment_thread_dismissed where login = $1`''','''`select count(*) from user_threads where login = $1 and agent_session_id is not null`''').save()
