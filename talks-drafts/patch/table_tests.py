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

