import subprocess, sys, threading
dsn = sys.argv[1]
class S:
    def __init__(s):
        s.p = subprocess.Popen(['psql', dsn, '-XqAt', '-v', 'ON_ERROR_STOP=1'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    def send(s, sql): s.p.stdin.write(sql + ";\n\\echo __done\n"); s.p.stdin.flush()
    def get(s):
        out = []
        while True:
            l = s.p.stdout.readline()
            if not l: raise SystemExit('psql ended: ' + ''.join(out))
            if l.strip() == '__done': return ''.join(out).strip()
            out.append(l)
    def __call__(s, sql): s.send(sql); return s.get()
def fresh(x):
    x("delete from user_threads; delete from user_agent_comment_thread_dismissed; delete from user_agent_reply_read; delete from comments where reply_to is not null")
    return x("select id||' '||login||' '||session_id from race_roots where i = 1").split()
A, B, P, X = S(), S(), S(), S()
ins = "insert into comments (author, body, direct_session_id, reply_to, created_at) values (jsonb_build_object('kind','session','id','{s}'), '{b}', '{s}', '{r}', {t})"
def read(p, root, login, lock):
    p("begin; select person_lock('%s', true)" % login)
    if lock: p.send("select lock_roots(array['%s'::uuid])" % root)
def finish(p, root, login):
    shown = p("select body from comments c where reply_to = '%s' and not exists (select from user_agent_reply_read l where l.login='%s' and l.reply_id = c.id) order by created_at" % (root, login)).split()
    p("select read_to('%s', array['%s'::uuid], coalesce((select array_agg(id) from comments where reply_to = '%s' and body = any(string_to_array('%s',',')) ), '{}')); commit" % (login, root, root, ','.join(shown)))
    return shown
def state(root, login):
    return X("select string_agg(c.body||':'||case when t.read_through >= c.created_at then 'time' when l.reply_id is not null then 'list' else 'unread' end, ' ' order by c.created_at) from comments c left join user_threads t on t.login='%s' and t.thread_id='%s' left join user_agent_reply_read l on l.login='%s' and l.reply_id=c.id where c.reply_to='%s'" % (login, root, login, root))
def late(move_back):
    root, login, s = fresh(X)
    if not move_back: X("alter table comments disable trigger user_agent_comment_thread_dismissed_clear")
    t = A("select clock_timestamp()")
    B(ins.format(s=s, b='B', r=root, t='clock_timestamp()'))
    read(P, root, login, True); P.get(); shown = finish(P, root, login)
    A(ins.format(s=s, b='A', r=root, t="'%s'" % t))
    X("alter table comments enable trigger user_agent_comment_thread_dismissed_clear")
    return shown, state(root, login)
def open_reply(lock):
    root, login, s = fresh(X)
    A("begin"); A(ins.format(s=s, b='A', r=root, t='clock_timestamp()'))
    B(ins.format(s=s, b='B', r=root, t='clock_timestamp()'))
    read(P, root, login, lock)
    if lock:
        waits = X("select pg_sleep(0.5), count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'").split('|')[1]
        A("commit"); P.get(); shown = finish(P, root, login)
    else:
        waits = '0'; shown = finish(P, root, login); A("commit")
    return waits, shown, state(root, login)
print('late reply, with the move back   ', late(True))
print('late reply, without it (control) ', late(False))
print('open reply, with the root lock   ', open_reply(True))
print('open reply, without it (control) ', open_reply(False))
