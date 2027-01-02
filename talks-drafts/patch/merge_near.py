import re
B='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/'
def res(p,new,n=1):
    s=open(B+p).read()
    pat=re.compile(r'<<<<<<< [^\n]*\n.*?>>>>>>> [^\n]*\n',re.S)
    assert len(pat.findall(s))==n,(p,len(pat.findall(s)))
    s=pat.sub(lambda m:new,s); open(B+p,'w').write(s)
D='internal/dispatch/'
res(D+'api/tests/inbox/marks_page_test.go','''		`insert into user_threads (login, thread_id, kind, project_key, read_through, dismissed_at, snoozed_until, version) values
			('alice', '`+laterAsk+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', null, '2026-01-07T00:00:00Z', 1),
			('alice', '`+ask+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', '2026-01-05T00:00:00.5Z', '2126-01-07T00:00:00Z', 4),
			('bob', '`+ask+`', 'ask', 'MARK', now(), null, now(), 1)`,
		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values
			('alice', '`+message+`', 'comment', 'ses-a', '2026-01-05T00:00:00Z', '2026-01-06T00:00:00Z')`)
''')
res(D+'api/tests/sight/sight_every_kind_test.go','''				update user_threads set read_through = now() - interval '1 day', dismissed_at = case when $2 then now() - interval '1 hour' end, snoozed_until = null
				where login = $1 and project_key is not null and read_through is not null`,
				login, write.dismissed)
			if write.dismissed {
				apitest.SeedExec(t, database, "dismiss the person's conversation",
					`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
					select $1, id, 'comment', direct_session_id, created_at, now() - interval '1 hour' from comments where id = $2::uuid`,
					login, seeded[login].conversation)
				storetest.PutAside(t, database.Pool, login, seeded[login].rows[question], time.Now().Add(24*time.Hour))
''')
res(D+'store/storetest/thread_parts.go','''// LetThreadRowsLackAPart lets a row of user_threads in database stand without a read_through on a comment or a message too,
// which the migrated schema refuses.
func LetThreadRowsLackAPart(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table user_threads drop constraint user_threads_snooze_alone, drop constraint user_threads_snoozed_kind`); err != nil {
''')
res(D+'store/table_statements.txt','''user_threads mark | how far a person read a thread that they wrote in or are named in, when somebody else last replied there, whether the person dismissed it, and until when they put a question aside; of a conversation with a session, how far they read it and whether they dismissed it
''')
res(D+'store/testdata/lock_form_migrations.txt','''20270102061500_snoozes_stand_in_user_threads.up.sql
20270102061502_pins_stand_alone.up.sql
20270102062003_conversations_stand_in_user_threads.up.sql
20270102062005_conversations_agree.up.sql
''')
res('loadtest/lists_test.go','''			seedCount{login + "'s thread marks", count("thread marks", `select count(*) from user_threads where login = $1 and kind = 'comment' and project_key is not null`, login), person.ThreadMarks},
			seedCount{login + "'s message marks", count("message marks", `select count(*) from user_threads where login = $1 and agent_session_id is not null`, login), person.MessageMarks},
			seedCount{login + "'s ask marks", count("ask marks", `select count(*) from user_threads where login = $1 and snoozed_until is not null`, login), person.AskMarks},
''')
res(D+'store/sqlfunctions_generated.go','''	"user_threads_snooze_states_old":                       {},
	"user_threads_to_conversation_dismissal":               {},
	"user_threads_to_reply_read":                           {},
''')
