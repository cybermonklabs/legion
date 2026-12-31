"""mix.py LABEL: writes without a pause while production's roll goes on beside one listener, and holds what each session gets against what was written.

The Dispatch program of the stack is wrapper.sh: it runs the old build, and on a word from here migrates, starts the new build on the same
port, and stops either. The sessions are two NATS clients that answer relay frames as a session does. Every post carries a mark of its own.
"""
import collections, http.client, json, os, socket, subprocess, sys, threading, time, urllib.error, urllib.request, uuid

LABEL = sys.argv[1]
U, L, LT, NATS, DSN, CTL = (os.environ[k] for k in ('DISPATCH_URL', 'ENVOY_URL', 'ENVOY_TOKEN', 'NATS_URLS', 'TESTER_DSN', 'CTL'))
OLD, NEW = os.environ['OLD_COMMIT'], os.environ['NEW_COMMIT']
A, R, ROLE = 'ses_tester_a_' + uuid.uuid4().hex[:8], 'ses_tester_r_' + uuid.uuid4().hex[:8], 'tester-role-' + uuid.uuid4().hex[:6]
bad, frames, posts, lock = [], collections.defaultdict(list), [], threading.Lock()
phase = 'before'
LONG = int(os.environ.get('TESTER_LONG', '35'))


def say(*a):
    print('tester:', LABEL, time.strftime('%H:%M:%S', time.gmtime()), *a, flush=True)


def check(what, ok, *more):
    say('OK ' if ok else 'BAD', what, *more)
    ok or bad.append(what)


def request(url, method, body=None, headers=None, web=urllib.request.build_opener()):
    q = urllib.request.Request(url, method=method, data=None if body is None else json.dumps(body).encode(), headers={'Content-Type': 'application/json', **(headers or {})})
    try:
        with web.open(q, timeout=30) as r:
            code, text = r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        code, text = e.code, e.read().decode()
    try:
        return code, json.loads(text)
    except ValueError:
        return code, text[:300]


class Person:
    """A person on one kept connection, named by the header that both builds trust. After nine requests it connects anew, so both builds get writes."""

    def __init__(self):
        self.c, self.used = None, 0

    def open(self):
        self.close()
        self.c, self.used = http.client.HTTPConnection(U.split('//')[1], timeout=30), 0

    def close(self):
        self.c and self.c.close()
        self.c = None

    def __call__(self, method, path, body=None, key=None):
        if self.c is None or self.used >= 9:
            self.open()
        self.used += 1
        headers = {'Origin': U, 'Sec-Fetch-Site': 'same-origin', 'Content-Type': 'application/json', 'X-Dispatch-User': 'ada@example.com'}
        if key:
            headers['Idempotency-Key'] = key
        try:
            self.c.request(method, path, None if body is None else json.dumps(body), headers)
            r = self.c.getresponse()
            text = r.read().decode()
        except Exception:
            self.close()
            raise
        if r.status == 401 or r.getheader('Connection', '').lower() == 'close':
            self.close()
        try:
            return r.status, json.loads(text)
        except ValueError:
            return r.status, text[:300]


main_person = Person()


def dispatch(method, path, body=None, key=None):
    return request(U + path, method, body, {'Origin': U}) if path == '/healthz' else main_person(method, path, body, key)


def listener(path, body):
    return request(L + path, 'POST', body, {'Authorization': 'Bearer ' + LT})


def sql(q):
    return subprocess.run(['psql', DSN, '-X', '-q', '-At', '-v', 'ON_ERROR_STOP=1', '-c', q], capture_output=True, text=True, check=True).stdout.strip()


class Client:
    def __init__(self, name):
        host, port = NATS.split('//')[1].split('@')[-1].rsplit(':', 1)
        self.s = socket.create_connection((host, int(port)), 5)
        self.s.settimeout(None)
        self.f, self.w = self.s.makefile('rb'), threading.Lock()
        self.f.readline()
        self.send(b'CONNECT ' + json.dumps(dict(verbose=False, pedantic=False, headers=True, name=name, lang='python', version='0', user='tester', **{'pass': 'tester'})).encode() + b'\r\nPING\r\n')

    def send(self, data):
        with self.w:
            self.s.sendall(data)

    def publish(self, subject, data, reply=b'', headers=None):
        if headers:
            h = b'NATS/1.0\r\n' + b''.join(f'{k}: {v}\r\n'.encode() for k, v in headers.items()) + b'\r\n'
            self.send(b'HPUB ' + subject + b' ' + (reply + b' ' if reply else b'') + b'%d %d\r\n' % (len(h), len(h) + len(data)) + h + data + b'\r\n')
        else:
            self.send(b'PUB ' + subject + b' ' + (reply + b' ' if reply else b'') + b'%d\r\n' % len(data) + data + b'\r\n')

    def messages(self):
        while line := self.f.readline():
            if line.startswith(b'PING'):
                self.send(b'PONG\r\n')
            elif line.startswith((b'MSG ', b'HMSG ')):
                part = line.split()
                size = int(part[-1])
                data = self.f.read(size + 2)[:size]
                head = {}
                if line.startswith(b'HMSG'):
                    n = int(part[-2])
                    for h in data[:n].decode().split('\r\n')[1:]:
                        if ': ' in h:
                            k, v = h.split(': ', 1)
                            head[k] = v
                    data, extra = data[n:], 2
                else:
                    extra = 1
                yield part[1], (part[3] if len(part) - extra == 4 else b''), head, data


def session(name):
    c = Client('tester-' + name)
    c.send(b'SUB notifications.envoy.deliver.' + name.encode() + b' 1\r\n')
    for _, reply, head, data in c.messages():
        if head.get('Envoy-Probe') == '1':
            reply and c.publish(reply, b'done')
            continue
        c.publish(reply, b'received')
        try:
            text = data.decode()
        except UnicodeDecodeError:
            text = ''
        with lock:
            frames[name].append((time.time(), head.get('Envoy-Subject', ''), int(head.get('Envoy-Stream-Seq', 0)), text))
        c.publish(reply, b'done')


def stream_api(subject, payload=None):
    c = Client('tester-admin')
    c.send(b'SUB _INBOX.tester 1\r\n')
    c.publish(b'$JS.API.' + subject.encode(), json.dumps(payload or {}).encode(), b'_INBOX.tester')
    for _, _, _, data in c.messages():
        c.s.close()
        return json.loads(data)


def health():
    code, h = dispatch('GET', '/healthz')
    return code, {k: h.get(k) for k in ('ok', 'nats', 'commit', 'outbox_nats', 'outbox_inbox', 'outbox_inbox_refused', 'outbox_one_at_a_time', 'outbox_publisher', 'missing_streams')} if isinstance(h, dict) else h


def until(what, f, limit):
    end, last = time.time() + limit, None
    while time.time() < end:
        if os.path.exists(os.path.join(CTL, 'died')):
            say('BAD a build ended by itself while waiting for:', what)
            os._exit(3)
        try:
            last = f()
            if last:
                return last
        except Exception as e:
            last = e
        time.sleep(0.3)
    check(what, False, 'not within', limit, 's; last', str(last)[:200])
    return None


def word(name):
    open(os.path.join(CTL, name), 'w').close()


def told(name):
    p = os.path.join(CTL, name)
    return open(p).read().strip() if os.path.exists(p) else ''


sql("insert into people (email, signed_in_at, member_kind) values ('ada@example.com', now(), 'full') on conflict (email) do update set member_kind = 'full'")
say('signed in', dispatch('GET', '/api/v1/me')[0], 'project', dispatch('POST', '/api/v1/projects', {'key': 'TSTK', 'name': 'tester stack', 'default_assignee': 'ada@example.com'}))
code, made = dispatch('POST', '/api/v1/issues', {'project': 'TSTK', 'title': 'one lane'})
KEY = (made.get('issue') or made).get('key') if isinstance(made, dict) else None
say('issue', code, KEY or made)
TOPIC = f'notifications.dispatch.issue.TSTK.{KEY}.comment.created'
code, made = dispatch('POST', '/api/v1/issues', {'project': 'TSTK', 'title': 'each event also to one session'})
KEY2 = (made.get('issue') or made).get('key') if isinstance(made, dict) else None
sql(f"update issues set route = 'session:{A}' where key = '{KEY2}'")
say('routed issue', code, KEY2, sql(f"select route from issues where key = '{KEY2}'"))
BATCHED = os.environ.get('TESTER_BATCHED') == '1'

for name in (A, R):
    threading.Thread(target=session, args=(name,), daemon=True).start()
time.sleep(1)


def register(name, topics):
    return listener('/v1/interests/subscribe', dict(session_id=name, dir='/tmp/' + name, title=name, topics=topics, driving=True, self_subscribed=True,
                                                   capabilities=['aside', 'btw', 'steer'], delivery=dict(consumer=True, epoch=name)))


say('session with the topic', *map(str, register(A, [TOPIC])))
say('session with the role', *map(str, register(R, [f'notifications.role.{ROLE}'])))
say('role', listener('/v1/roles/set', dict(session_id=R, role=ROLE)))
beating = True


def beat():
    while beating:
        time.sleep(12)
        for name, topics in ((A, [TOPIC]), (R, [f'notifications.role.{ROLE}'])):
            try:
                code, answer = register(name, topics)
                if code != 200:
                    say('a registration answered', code, str(answer)[:160])
            except Exception as e:
                say('a registration failed', str(e)[:120])


threading.Thread(target=beat, daemon=True).start()
count = 0


def write(kind, who=None):
    global count
    who = who or Person()
    with lock:
        count += 1
        mark = f'mark-{count:05d}-{kind}-x'
    if kind == 'comment':
        path, body = f'/api/v1/issues/{KEY}/comments', {'body': mark}
    elif kind == 'routed':
        path, body = f'/api/v1/issues/{KEY2}/comments', {'body': mark}
    elif kind == 'mention':
        path, body = f'/api/v1/issues/{KEY}/comments', {'body': mark, 'mentions': [{'target': 'session:' + A, 'delivery': 'aside'}]}
    elif kind == 'direct':
        path, body = f'/api/v1/issues/{KEY}/messages', {'body': mark, 'target': 'session:' + A, 'delivery': 'aside'}
    elif kind == 'plaindirect':
        path, body = f'/api/v1/agents/{A}/messages', {'body': mark, 'delivery': 'aside'}
    else:
        path, body = f'/api/v1/issues/{KEY}/messages', {'body': mark, 'target': 'role:' + ROLE, 'delivery': 'aside'}
    key, mine, began, tries = str(uuid.uuid4()), phase, time.time(), 0
    while True:
        tries += 1
        try:
            code, answer = who('POST', path, body, key)
        except Exception as e:
            code, answer = 0, str(e)
        if code in (200, 201) or tries >= 40 or code in (400, 403, 404, 422):
            break
        time.sleep(0.25)
    with lock:
        posts.append(dict(mark=mark, kind=kind, phase=mine, at=began, done=time.time(), code=code, tries=tries, answer=None if code in (200, 201) else str(answer)[:200]))


writing = True
one_writer = threading.Lock()


def in_one_commit(issue, kind, n):
    """n events of one issue in one transaction, as events.Broker appends a run: one insert, one new last_seq. Each is a stored comment's event with a mark of its own."""
    global count
    with lock:
        marks = [f'mark-{count + i:05d}-{kind}-x' for i in range(1, n + 1)]
        count += n
    began = time.time()
    sql(f"""with i as (select last_seq from issues where key = '{issue}' for update),
        s as (select type, actor, payload::text as p, notify from events where issue_key = '{issue}' and type = 'comment.created' and payload::text ~ 'mark-[0-9]+-[a-z]+-x' and not payload::text ~ '"mentions": \\[\\{{' order by id desc limit 1),
        ins as (insert into events (issue_key, seq, type, actor, payload, notify)
          select '{issue}', i.last_seq + m.ord, s.type, s.actor, regexp_replace(s.p, 'mark-[0-9]+-[a-z]+-x', m.mark, 'g')::jsonb, s.notify
          from s, i, unnest(array[{','.join("'" + m + "'" for m in marks)}]) with ordinality as m(mark, ord) order by m.ord returning seq)
        update issues set last_seq = (select max(seq) from ins) where key = '{issue}'""")
    done = time.time()
    with lock:
        posts.extend(dict(mark=m, kind=kind, phase=phase, at=began, done=done, code=201, tries=1, answer=None) for m in marks)
    until('the commit is marked published', lambda: sql(f"select count(*) from events where issue_key = '{issue}' and published_at is null") == '0', 30)
    return sql(f"select count(*) || ' events, the last recorded ' || round(max(extract(epoch from published_at - created_at))::numeric, 3) || ' s after the write began' from events where issue_key = '{issue}' and payload::text ~ 'mark-({'|'.join(m[5:10] for m in marks)})-'")


def runs():
    text = urllib.request.urlopen(U + '/metrics', timeout=10).read().decode()
    return {l.split('outcome="')[1].split('"')[0]: float(l.rsplit(' ', 1)[1]) for l in text.splitlines() if l.startswith('envoy_dispatch_outbox_windows_total{')}


def writer():
    kinds = ['comment', 'mention', 'direct', 'routed', 'role', 'plaindirect', 'comment', 'routed']
    n, who = 0, Person()
    while writing:
        with one_writer:
            write(kinds[n % len(kinds)], who)
        n += 1
        time.sleep(0.08 if LONG < 100 else 0.3)


W = threading.Thread(target=writer)
until('the old build has the publisher hold', lambda: health()[1].get('outbox_publisher'), 60)
say('old build', health())
first = stream_api('STREAM.INFO.ENVOY_NOTIFICATIONS')['config']
say('stream made by this listener: allow_batched', first.get('allow_batched'), 'metadata', {k: v for k, v in (first.get('metadata') or {}).items() if 'envoy' in k.lower()})
if BATCHED:
    answer = stream_api('STREAM.UPDATE.ENVOY_NOTIFICATIONS', {**first, 'allow_batched': True})
    now = stream_api('STREAM.INFO.ENVOY_NOTIFICATIONS')['config']
    check('the stream allows batches', now.get('allow_batched') is True, str(answer.get('error')))
phase = '1 old servers, writing'
W.start()
time.sleep(25)
if os.environ.get('TESTER_MODE') != 'steady':
    phase = '2 the new build migrates'
    began = time.time()
    word('migrate')
    until('the migrate step ends', lambda: told('migrated'), 600)
    say('migrate ended with', told('migrated'), 'after', round(time.time() - began, 1), 's')
    if told('migrated') != '0':
        say('its last lines', subprocess.run(['tail', '-c', '1500', os.path.join(CTL, 'migrate.log')], capture_output=True, text=True).stdout)
    phase = '3 both serve'
    word('start-new')
    seen = until('the new build answers', lambda: (h := health())[1].get('commit') == NEW and h, 300)
    say('new build', seen)
    until('the new build is ready', lambda: told('new-ready'), 200)
    time.sleep(12)
    check("the new outbox's inbox is confirmed", bool(seen) and until('the new inbox', lambda: (h := health()[1]).get('commit') == NEW and h.get('outbox_inbox') == 'confirmed', 60))
    phase = '4 new servers alone'
    word('stop-old')
    at = time.time()
    until('the old build is gone', lambda: told('old-gone'), 120)
    say('the old build left after', round(time.time() - at, 1), 's with', told('old-gone'))
    until('the new build has the publisher hold', lambda: (h := health()[1]).get('commit') == NEW and h.get('outbox_publisher'), 60)
    time.sleep(LONG)
    say('new build alone', health())
    phase = '4b 120 events in one commit'
    with one_writer:
        for turn in range(3):
            for issue, kind in ((KEY, 'comment'), (KEY2, 'routed')):
                before = runs()
                said = in_one_commit(issue, kind, 120)
                after = runs()
                more = {k: after.get(k, 0) - before.get(k, 0) for k in set(before) | set(after)}
                say('one commit on', issue, kind, said, '; runs of a lane', more)
                check('one commit: 120 events recorded within 1 s', said.startswith('120 ') and float(said.split('recorded ')[1].split(' ')[0]) <= 1, said)
                BATCHED and check('one commit: it went in a few batches, and none stopped', (2 if kind == 'comment' else 3) <= more.get('batch', 0) <= 12 and not more.get('stopped') and not more.get('one_at_a_time'), more)
    phase = '5 a burst on the new build'
    burst = [threading.Thread(target=write, args=(k,)) for _ in range(60) for k in ('comment', 'routed')]
    [t.start() for t in burst]
    [t.join() for t in burst]
    time.sleep(6)
    text = urllib.request.urlopen(U + '/metrics', timeout=10).read().decode()
    windows = {l.split('outcome="')[1].split('"')[0]: float(l.rsplit(' ', 1)[1]) for l in text.splitlines() if l.startswith('envoy_dispatch_outbox_windows_total{')}
    unsent = [l for l in text.splitlines() if l.startswith('envoy_dispatch_outbox_oldest_unsent_seconds')]
    say('runs of a lane by outcome', windows, 'oldest unsent', unsent)
    if BATCHED:
        check('the new worker sends batches, and none of them stopped', windows.get('batch', 0) > 0 and windows.get('stopped', 0) == 0 and windows.get('one_at_a_time', 0) == 0, windows)
    else:
        check('the new worker sends no batch on a stream without allow_batched', windows.get('batch', 0) == 0 and windows.get('stopped', 0) == 0, windows)
    phase = '6 the old build again, both serve'
    word('start-old')
    until('the old build is back', lambda: told('old-ready-2'), 200)
    time.sleep(8)
    phase = '7 back on the old servers'
    word('stop-new')
    until('the new build is gone', lambda: told('new-gone'), 120)
    until('the old build has the hold again', lambda: (h := health()[1]).get('commit') == OLD and h.get('outbox_publisher'), 60)
    time.sleep(20)
phase = '8 to the end'
time.sleep(20 if os.environ.get('TESTER_MODE') == 'steady' else 0)
writing = False
W.join()
until('every event is marked published', lambda: sql('select count(*) from events where published_at is null') == '0', 60)
until('no intent is open', lambda: sql("select count(*) from delivery_intents where state = 'pending'") == '0', 60)
time.sleep(8)
say('events', sql("select count(*) || ' written, ' || count(published_at) || ' published, longest ' || round(max(extract(epoch from published_at - created_at))::numeric, 2) || ' s' from events"))
say('intents', sql("select string_agg(s, ', ') from (select post_kind || ' ' || state || ' ' || count(*) as s from delivery_intents group by post_kind, state order by 1) x"))
say('deliveries of messages', sql("select string_agg(s, ', ') from (select state || ' ' || count(*) as s from message_deliveries group by state order by 1) x"),
    'of mentions', sql("select string_agg(s, ', ') from (select state || ' ' || count(*) as s from comment_deliveries group by state order by 1) x"))


def form(s):
    if s.startswith('notifications.dispatch.issue.'):
        return 'topic with project' if s.count('.TSTK.') else 'topic without project'
    return 'role lane' if '.role.' in s else 'session'


def judge(note):
    """Each mark against the stored copies its sessions got: how many by kind and phase, order, and the time from the post to the first frame."""
    found = []
    with lock:
        got = {name: list(rows) for name, rows in frames.items()}
        written = sorted((p for p in posts if p['code'] in (200, 201)), key=lambda p: p['mark'])
    copies, repeats = collections.defaultdict(dict), 0
    for name, rows in got.items():
        for when, subject, seq, text in rows:
            i = text.find('mark-')
            if i < 0:
                continue
            mark = text[i:].split('-x', 1)[0] + '-x'
            if (name, seq) in copies[mark]:
                repeats += 1
            copies[mark].setdefault((name, seq), (when, subject))
    table = collections.defaultdict(collections.Counter)
    slow = collections.defaultdict(float)
    for p in written:
        c = copies.get(p['mark'], {})
        subjects = collections.Counter((n, s) for (n, _), (_, s) in c.items())
        kinds = collections.Counter(form(s) for _, s in c.values())
        shape = ' + '.join(f'{n} {k}' for k, n in sorted(kinds.items())) or 'NOTHING'
        table[p['kind']][p['phase'], shape] += 1
        if c:
            slow[p['phase']] = max(slow[p['phase']], min(w for w, _ in c.values()) - p['at'])
        if not c or any(n > 1 for n in subjects.values()):
            found.append((p['mark'], p['phase'], shape))
    for kind, rows in table.items():
        by = collections.defaultdict(dict)
        for (ph, shape), n in rows.items():
            by[ph][shape] = n
        note and say('  ', kind, {ph: by[ph] for ph in sorted(by)})
    note and say('   slowest first copy by phase, s', {k: round(v, 2) for k, v in sorted(slow.items())}, '; frames offered again under the same number', repeats)
    turned = []
    serial = [p for p in written if not p['phase'].startswith('5')]
    for name, want in ((A, ('comment', 'mention')), (A, ('routed',)), (A, ('direct',)), (A, ('plaindirect',)), (R, ('role',))):
        for sort in ('topic with project', 'topic without project', 'session', 'role lane'):
            last = (0, '')
            for p in serial:
                if p['kind'] in want:
                    for (n, seq), (_, s) in copies.get(p['mark'], {}).items():
                        if n == name and form(s) == sort:
                            if seq < last[0]:
                                turned.append((last[1], p['mark'], p['phase']))
                            last = max(last, (seq, p['mark']))
    return found, turned, table


refused = [p for p in posts if p['code'] not in (200, 201)]
again = [p for p in posts if p['tries'] > 1 and p['code'] in (200, 201)]
say('posts', len(posts), 'by kind', dict(collections.Counter(p['kind'] for p in posts)), '; posted at a second try', [(p['mark'], p['phase'], p['tries']) for p in again][:12])
check('every post was taken', not refused, [(p['mark'], p['phase'], p['code'], p['answer']) for p in refused][:6])
found, turned, table = judge(True)
with lock:
    routed = {p['mark'] for p in posts if p['phase'].startswith('4b') and p['kind'] == 'routed'}
    on = collections.Counter(s.replace(A, '<session>') for _, s, _, text in frames[A] if 'mark-' in text and text[text.find('mark-'):].split('-x', 1)[0] + '-x' in routed)
rows = collections.Counter()
for line in sql("select unnest(published_destinations) as d, count(*) from events where issue_key = '%s' and payload::text ~ 'mark-[0-9]+-routed' and id in (select id from events where created_at >= (select min(created_at) from events where payload::text ~ 'mark-(%s)-')) group by 1" % (KEY2, '|'.join(sorted(m[5:10] for m in routed)[:1] or ['none']))).splitlines():
    d, n = line.rsplit('|', 1)
    if 'agent' in d:
        rows[d.replace(A, '<session>')] += int(n)
want = 'notifications.dispatch.agent.TSTK.<session>' if os.environ.get('TESTER_FORM') == 'on' else 'notifications.agent.<session>'
say('subjects of the copies from the first one commit on, by the events table', dict(rows), '; the frames name', dict(on))
check('the copies of the one commits went on the subject of the form asked for', rows.get(want, 0) >= 360, dict(rows))
check('every post reached its session, and no subject twice', not found, len(found), found[:12])
check('in the order written, for each way of sending', not turned, len(turned), turned[:8])
shapes = {k: {s for _, s in v} for k, v in table.items()}
check('each kind arrives the same way in every phase', all(len(v) == 1 for v in shapes.values()), shapes)
last = stream_api('STREAM.INFO.ENVOY_NOTIFICATIONS')['config']
check('allow_batched as it was set', bool(last.get('allow_batched')) == BATCHED)
say('stream at the end: allow_batched', last.get('allow_batched'), 'subjects', len(last.get('subjects', [])), 'against', len(first.get('subjects', [])), 'at first')

say('--- control: one stored event is stored again under another id')
with lock:
    model, CONTROL = next((text, subject) for _, subject, _, text in reversed(frames[A]) if subject.startswith('notifications.dispatch.issue.'))
c = Client('tester-control')
c.publish(CONTROL.encode(), model.encode(), b'', {'Nats-Msg-Id': 'tester-control-' + uuid.uuid4().hex})
until('the control copy arrives', lambda: len(judge(False)[0]) > len(found), 30)
caught = judge(False)[0]
check('control: the reader notices the second copy', len(caught) == len(found) + 1, caught[-1:])
beating = False
say('MIX DONE', 'bad', bad)
sys.exit(1 if bad else 0)
