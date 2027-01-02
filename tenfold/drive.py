"""Dispatch on ten times production's rows: the fill, and one hour of agents' edits and uploads beside the server's own steps."""
import json, os, random, re, secrets, signal, socket, subprocess, sys, threading, time, urllib.error, urllib.parse, urllib.request
ADMIN, OUT, DB, BIN = os.environ["LEGION_TEST_PG_DSN"], os.environ["OUT"], "tenfold", os.environ.get("BIN")
T0 = time.time()
def say(text): print("%7.1f|%s" % (time.time() - T0, text), flush=True)
def dsn(db): return urllib.parse.urlunsplit(urllib.parse.urlsplit(ADMIN)._replace(path="/" + db))
ENV = dict(os.environ, PGOPTIONS="-c statement_timeout=0 -c idle_in_transaction_session_timeout=0 -c transaction_timeout=0 -c lock_timeout=0")
def sql(text, db=DB, quiet=False):
    r = subprocess.run(["psql", dsn(db), "-XAtq", "-v", "ON_ERROR_STOP=1", "-F", "|", "-f", "-"], input=text, text=True, capture_output=True, env=ENV)
    if r.returncode:
        if quiet: return None
        raise SystemExit("SQL failed: %s\n%s" % (text[:600], r.stderr[:1500]))
    return r.stdout.strip()
def until(bound, f, every=0.5):
    t = time.time()
    while time.time() - t < bound:
        if f(): return time.time() - t
        time.sleep(every)
    return None

class Server:
    def __init__(self, tag, db, binary, wait=True, **extra):
        self.born = time.time()
        s = socket.socket(); s.bind(("127.0.0.1", 0)); self.port = s.getsockname()[1]; s.close()
        s = socket.socket(); s.bind(("127.0.0.1", 0)); self.pprof = s.getsockname()[1]; s.close()
        e = dict(PATH=os.environ["PATH"], HOME="/nonexistent", XDG_CONFIG_HOME="/nonexistent", XDG_DATA_HOME="/nonexistent", DATABASE_URL=dsn(db),
                 DISPATCH_AGENT_TOKEN=secrets.token_hex(24), DISPATCH_IDENTITY="header:X-Dispatch-User", DISPATCH_IDENTITY_HEADER_TRUSTED="1",
                 DISPATCH_LISTEN_HOST="127.0.0.1", DISPATCH_SIGNING_KEY="7364" * 16, DISPATCH_WEB_DIST=OUT, DISPATCH_NATS_DISABLED="1",
                 DISPATCH_PORT=str(self.port), DISPATCH_PPROF_PORT=str(self.pprof), DISPATCH_SERVER_URL="http://127.0.0.1:%d" % self.port, ENVOY_URL="http://127.0.0.1:9")
        e.update(extra); e = {k: v for k, v in e.items() if v is not None}; self.token = e["DISPATCH_AGENT_TOKEN"]
        self.log = "%s/server-%s.log" % (OUT, tag)
        self.p = subprocess.Popen([binary], env=e, stdout=open(self.log, "w"), stderr=subprocess.STDOUT)
        if not wait: return
        t = time.time()
        while True:
            if self.p.poll() is not None: raise SystemExit("server %s exited %s:\n%s" % (tag, self.p.returncode, self.text()[-3000:]))
            try:
                if urllib.request.urlopen(self.url("/healthz"), timeout=5).status == 200: break
            except (urllib.error.URLError, ConnectionError, TimeoutError): pass
            if time.time() - t > 3600: raise SystemExit("no health in 3600 s\n" + self.text()[-3000:])
            time.sleep(0.2)
    def text(self): return open(self.log, errors="replace").read()
    def url(self, path): return "http://127.0.0.1:%d%s" % (self.port, path)
    def call(self, method, path, body=None, agent=False):
        who = {"Authorization": "Bearer " + self.token} if agent else {"X-Dispatch-User": "alice"}
        if agent and body is not None: body = dict(body, actor={"kind": "session", "id": "load-%d" % random.randrange(400)})
        req = urllib.request.Request(self.url(path), method=method, data=None if body is None else json.dumps(body).encode(), headers=dict(who, **{"Content-Type": "application/json"}))
        try:
            with urllib.request.urlopen(req, timeout=300) as r:
                raw = r.read(); return r.status, (json.loads(raw) if raw else None)
        except urllib.error.HTTPError as err: return err.code, err.read().decode(errors="replace")[:600]
        except (OSError, ValueError) as err: return 0, repr(err)[:300]
    def ok(self, method, path, body=None):
        status, answer = self.call(method, path, body)
        if status not in (200, 201, 204): raise SystemExit("%s %s answered %s: %s" % (method, path, status, answer))
        return answer
    def rooms(self): return json.loads(urllib.request.urlopen("http://127.0.0.1:%d/debug/vars" % self.pprof, timeout=60).read())["dispatch_rooms"]
    def vars(self): return json.loads(urllib.request.urlopen("http://127.0.0.1:%d/debug/vars" % self.pprof, timeout=60).read())
    def memory(self, field="VmRSS"):
        for line in open("/proc/%d/status" % self.p.pid):
            if line.startswith(field): return int(line.split()[1]) << 10
    def gauge(self, name):
        try:
            req = urllib.request.Request(self.url("/metrics"), headers={"X-Dispatch-User": "alice"})
            for line in urllib.request.urlopen(req, timeout=60).read().decode().splitlines():
                if line.startswith(name + " ") or line.startswith(name + "{"): return float(line.split()[-1])
        except OSError as e: print("GAUGE|%s|%s" % (name, e))
    def stop(self):
        if self.p.poll() is None:
            self.p.send_signal(signal.SIGTERM)
            try: self.p.wait(90)
            except subprocess.TimeoutExpired: self.p.kill(); self.p.wait()


WORDS = "change document issue server block index write read agent person list table step limit hour result check plan task row text page link open close store save version count lock".split()
def prose(r, n): return " ".join(r.choice(WORDS) for _ in range(n))
def markdown(r, blocks, cited, share=0.3):
    """A document in production's mix: paragraphs, headings, list items and plan-like lines, a share of them with a link to an issue."""
    out = []
    for n in range(blocks):
        link = " See TEN-%d." % r.randrange(2, cited + 2) if r.random() < share else ""
        kind = r.random()
        if kind < 0.08: out.append("## %s %d" % (prose(r, 4), n))
        elif kind < 0.55: out.append("%s %d.%s" % (prose(r, r.randrange(8, 40)), n, link))
        else: out.append("- %s %d.%s" % (prose(r, r.randrange(4, 20)), n, link))
    return "\n\n".join(out) + "\n"
def reworded(r, text, share):
    lines = text.split("\n\n")
    for n, line in enumerate(lines):
        if r.random() < share and line.strip(): lines[n] = line.rstrip("\n") + " " + prose(r, 3)
    return "\n\n".join(lines).rstrip("\n") + "\n"
def upload(server, key, name, text, artifact=None):
    body = {"name": name, "content": text}
    if artifact: body["precondition"] = {"document": server.ok("GET", "/api/v1/artifacts/%s/text" % artifact)["token"]}
    t = time.time(); status, answer = server.call("POST", "/api/v1/issues/%s/artifacts" % key, body); return time.time() - t, status, answer
def indexed(artifact): return sql("select coalesce((select to_jsonb(d)::text from document_block_versions d where artifact_id = '%s'), 'none') || ' of ' || (select max(number) from artifact_versions where artifact_id = '%s')" % (artifact, artifact))
def counts(): return dict((r.split("|")[0], [int(x) for x in r.split("|")[1:]]) for r in sql("select relname, n_tup_ins, n_tup_upd, n_tup_del, n_live_tup from pg_stat_user_tables").split("\n"))
def delta(title, before):
    time.sleep(12); now = counts()
    for k in sorted(now, key=lambda k: -(now[k][0] - before[k][0] if k in before else now[k][0])):
        d = [a - b for a, b in zip(now[k], before.get(k, [0] * 4))]
        if any(d[:3]): say("ROWS|%s|%s|inserted %d, updated %d, deleted %d, live now %d" % (title, k, d[0], d[1], d[2], now[k][3]))
    return now
def look():
    sql("drop database if exists %s with (force)" % DB, "postgres"); sql("create database %s" % DB, "postgres")
    s = Server("look", DB, BIN); say("MIGRATED|%.0f s" % (time.time() - s.born)); r = random.Random(7364)
    say("PROJECT|%s" % (s.call("POST", "/api/v1/projects", {"key": "TEN", "name": "Ten times"}),))
    for n in range(620):
        status, answer = s.call("POST", "/api/v2/issues", {"project": "TEN", "title": "Issue %d %s" % (n, prose(r, 5)), "force": True})
        if status != 201: raise SystemExit("issue %d: %s %s" % (n, status, answer))
    say("ISSUES|620, the last is %s" % answer.get("key")); time.sleep(12); before = counts()
    text = markdown(r, 2100, 600); took, status, answer = upload(s, "TEN-1", "filled.md", text)
    say("UPLOAD|%d bytes|%s in %.2f s|%s" % (len(text), status, took, str(answer)[:300])); artifact = answer["artifact"]["id"]
    say("INDEX|%s|after %s" % (indexed(artifact), until(120, lambda: '"version' in indexed(artifact) or "{" in indexed(artifact)))); before = delta("upload of 2,100 blocks", before)
    for n in (2, 3):
        text = reworded(r, text, 0.8); took, status, answer = upload(s, "TEN-1", "filled.md", text, artifact); say("UPLOAD|version %d|%s in %.2f s" % (n, status, took)); time.sleep(5); before = delta("version %d, 80%% reworded" % n, before); say("INDEX|%s" % indexed(artifact))
    for n in range(3):
        t = time.time(); status, answer = s.call("POST", "/api/v1/artifacts/%s/edits" % artifact, {"ops": [{"op": "insert", "after": "end", "markdown": "Agent %d writes." % n}], "summary": "an edit"}); say("EDIT|%s in %.2f s|%s" % (status, time.time() - t, str(answer)[:160]))
    before = delta("three edits", before)
    for t in ("graph_nodes", "document_blocks", "document_block_texts", "graph_tuples", "block_refs", "refs", "embeddings", "document_block_versions", "artifact_versions", "doc_updates"):
        print(subprocess.run(["psql", dsn(DB), "-Xq", "-c", "\\d+ public." + t], capture_output=True, text=True, env=ENV).stdout[:9000], flush=True)
        say("SAMPLE|%s|%s" % (t, (sql("select to_jsonb(x)::text from %s x limit 3" % t, quiet=True) or "no")[:1800]))
    say("ALWAYS|%s" % sql("select tgrelid::regclass || ' ' || tgname from pg_trigger where tgenabled = 'A' and not tgisinternal order by 1").replace("\n", ", "))
    for line in s.text().splitlines()[-12:]: print("LOG|" + line[:500])
    s.stop(); say("SETTINGS|%s" % sql("select string_agg(name || '=' || setting, ' ') from pg_settings where name in ('file_copy_method','wal_level','fsync','full_page_writes','synchronous_commit','shared_buffers','max_wal_size')"))
    for strategy in ("file_copy", "wal_log"):
        t = time.time(); got = sql("create database copied_%s template %s strategy %s" % (strategy, DB, strategy), "postgres", quiet=True); say("COPY|%s|%s|%.2f s" % (strategy, "made" if got is not None else "refused", time.time() - t))

# The blocks of the documents that production's busiest hour of uploads wrote (1 January 2027, 03:00Z): 681 documents, 1,524 versions, 367 new.
SIZES = [(0, 1), (0.1, 1), (0.25, 2), (0.5, 11), (0.75, 67), (0.9, 196), (0.95, 407), (0.99, 1474), (1, 3093)]
def size(r):
    p = r.random()
    for (a, x), (b, y) in zip(SIZES, SIZES[1:]):
        if p <= b: return max(1, round(x * (y / x) ** ((p - a) / (b - a))))
def at(took, q): return took[min(len(took) - 1, int(len(took) * q))] if took else -1
STEPS = ("dispatch: a step kept its locks for as long as it may and was stopped", "dispatch: a step kept its locks for longer than a step usually may")
COUNTS = ("envoy_dispatch_background_holds_ended_total", "envoy_dispatch_background_holds_passed_total")
def step_counts(server):
    """Each count of a step that reached its limit, by step, and how many series the server shows."""
    try: text = urllib.request.urlopen(urllib.request.Request(server.url("/metrics"), headers={"X-Dispatch-User": "alice"}), timeout=60).read().decode()
    except OSError as e: return {"no answer": repr(e)}, -1
    lines = [x for x in text.splitlines() if x.startswith(COUNTS)]; return {x.rsplit(" ", 1)[0].replace("envoy_dispatch_background_", ""): float(x.rsplit(" ", 1)[1]) for x in lines if float(x.rsplit(" ", 1)[1])}, len(lines)
def step_lines(server): return [x for x in server.text().splitlines() if any(y in x for y in STEPS)]
class Holds:
    """Each lock of an issue, document or project that a session of the server keeps for over 0.3 s, read from pg_locks every 50 ms."""
    SQL = """do $$ declare r record; begin
      create temp table if not exists kept(vx text primary key, since timestamptz, seen timestamptz, what text) on commit preserve rows; commit;
      loop
        insert into kept select l.virtualtransaction, clock_timestamp(), clock_timestamp(), max(left(regexp_replace(a.query, '\\s+', ' ', 'g'), 110)) from pg_locks l join pg_stat_activity a on a.pid = l.pid
          where l.locktype = 'advisory' and l.classid = 1331121746 and l.objsubid = 2 and l.granted and l.mode = 'ExclusiveLock' group by 1 on conflict (vx) do update set seen = excluded.seen, what = case when excluded.what like 'commit%%' then kept.what else excluded.what end;
        for r in delete from kept where seen < clock_timestamp() - interval '0.4 s' returning extract(epoch from seen - since) as held, what loop if r.held > 0.3 then raise notice 'KEPT %% %%', round(r.held::numeric, 3), r.what; end if; end loop;
        commit; perform pg_sleep(0.05);
      end loop; end $$"""
    def __init__(self):
        self.held = []; self.p = subprocess.Popen(["psql", dsn(DB), "-XAtq", "-c", self.SQL.replace("%%", "%")], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True, env=ENV); self.other = []
        threading.Thread(target=self.read, daemon=True).start()
    def read(self):
        for line in self.p.stderr:
            m = re.search(r"KEPT ([0-9.]+) (.*)", line)
            if m: self.held.append((float(m.group(1)), m.group(2)))
            elif not line.startswith("CONTEXT"): self.other.append(line.strip()[:200])
    def end(self): self.p.send_signal(signal.SIGINT); self.p.wait(20)
class Load:
    def __init__(self, server, seed, issues=600, prefix="doc"):
        self.prefix = prefix; self.s, self.r, self.issues, self.docs, self.done, self.lock = server, random.Random(seed), issues, [], [], threading.Lock()
    def note(self, kind, took, status, answer, blocks=0):
        with self.lock: self.done.append((kind, took, status, str(answer)[:160] if status not in (200, 201) else "", blocks, time.time()))
    def new(self, blocks=None):
        with self.lock: n = len(self.docs) + 1; doc = dict(n=n, key="TEN-%d" % self.r.randrange(2, self.issues), name="%s-%d.md" % (self.prefix, n), blocks=blocks or size(self.r), busy=threading.Lock(), id=None, writes=0); seed = self.r.random(); self.docs.append(doc)
        text = markdown(random.Random(seed), doc["blocks"], self.issues)
        took, status, answer = upload(self.s, doc["key"], doc["name"], text); self.note("new document", took, status, answer, doc["blocks"])
        if status == 201: doc["id"] = answer["artifact"]["id"]
        return doc
    def pick(self):
        """A few documents get most of the versions, and larger documents get more of them: 228 blocks for each version in production. One document gets at most 150 writes."""
        for _ in range(200):
            with self.lock:
                some = [self.docs[int(len(self.docs) * self.r.random() ** 2)] for _ in range(3 + (self.r.random() < 0.4))]; doc = max(some, key=lambda d: d["blocks"])
                if doc["writes"] >= 150: continue
            if doc["id"] and doc["blocks"] != 2400 and doc["busy"].acquire(blocking=False): doc["writes"] += 1; return doc
        raise RuntimeError("no free document")
    def again(self):
        doc = self.pick()
        try:
            status, read = self.s.call("GET", "/api/v1/artifacts/%s/text" % doc["id"], agent=True)
            if status != 200: return self.note("read before a version", 0, status, read)
            with self.lock: r = random.Random(self.r.random())
            body = {"name": doc["name"], "content": reworded(r, read["markdown"], r.choice((0.02, 0.1, 0.5))) + "\n" + prose(r, 6) + "\n", "precondition": {"document": read["token"]}}
            t = time.time(); status, answer = self.s.call("POST", "/api/v1/issues/%s/artifacts" % doc["key"], body, agent=True); self.note("new version", time.time() - t, status, answer, doc["blocks"])
        finally: doc["busy"].release()
    def edit(self, person):
        doc = self.pick()
        try:
            n = secrets.token_hex(4); t = time.time(); status, answer = self.s.call("POST", "/api/v1/artifacts/%s/edits" % doc["id"], {"ops": [{"op": "insert", "after": "end", "markdown": "Note %s is here." % n}], "summary": "an edit"}, agent=not person)
            self.note("a person's edit" if person else "an agent's edit", time.time() - t, status, answer, doc["blocks"])
        finally: doc["busy"].release()
    def run(self, seconds, uploads, edits, title):
        """uploads and edits at random moments of the time, as they come in production."""
        plan = sorted([(self.r.random() * seconds, "upload") for _ in range(uploads)] + [(self.r.random() * seconds, "edit") for _ in range(edits)]); began = time.time(); late = [0.0]; gate = threading.Semaphore(64); threads = []
        def act(kind, x):
            try:
                if kind == "upload": self.new() if x < 367 / 1524 else self.again()
                else: self.edit(x < 0.1)
            except Exception as e: self.note("failed call", 0, -1, repr(e))
            finally: gate.release()
        for moment, kind in plan:
            time.sleep(max(0, began + moment - time.time())); gate.acquire(); late[0] = max(late[0], time.time() - began - moment)
            with self.lock: x = self.r.random()
            threading.Thread(target=act, args=(kind, x), daemon=True).start()
        for _ in range(64): gate.acquire()
        say("LOAD|%s|%d uploads and %d edits planned in %d s|ended after %.0f s, a call began at most %.1f s late" % (title, uploads, edits, seconds, time.time() - began, late[0]))
def report(title, done):
    kinds = {}
    for row in done: kinds.setdefault(row[0], []).append(row)
    for kind, rows in sorted(kinds.items()):
        took = sorted(x[1] for x in rows); codes = {}
        for x in rows: codes[x[2]] = codes.get(x[2], 0) + 1
        say("CALLS|%s|%s|%d, %d blocks for each|answers %s|seconds: middle %.3f, p95 %.3f, p99 %.3f, longest %.3f" % (title, kind, len(rows), sum(x[4] for x in rows) / len(rows), codes, at(took, 0.5), at(took, 0.95), at(took, 0.99), took[-1]))
        for why in sorted({re.sub(r"[0-9a-f-]{36}|[0-9]+", "<n>", x[3]) for x in rows if x[3]})[:4]: say("ANSWER|%s|%s|%s" % (title, kind, why))
def owed(): return sql("select count(*) || ' documents owe their index, the oldest for ' || coalesce(round(max(extract(epoch from now() - v.created_at)))::text, '0') || ' s' from artifacts a cross join lateral (select number, created_at from artifact_versions where artifact_id = a.id order by number desc limit 1) v left join document_block_versions d on d.artifact_id = a.id where a.issue_key in (select key from issues where project_key = 'TEN') and a.kind = 'doc' and coalesce(d.version, 0) < v.number")
FAILS = []
def check(name, good, detail=""):
    say("%s|%s|%s" % ("ok" if good else "FAIL", name, detail))
    if not good: FAILS.append(name)
def start(tag, binary=None):
    s = Server(tag, DB, binary or BIN, DISPATCH_TEST_MEMORY_LIMIT_BYTES=str(24 << 30), DISPATCH_OPEN_DOCUMENTS_LIMIT=str(8 << 30), GOMAXPROCS="8"); say("START|%s|healthy after %.0f s" % (tag, time.time() - s.born)); return s
def long_past_texts(s, documents, blocks, numbers):
    """Work for the pass that shortens past block texts (#17319): documents with long paragraphs in several versions, two days old. Then the pass is switched on. keep_the_pass_at_work leads it to them."""
    began = time.time(); r = random.Random(17319); texts = [[prose(r, 800) for _ in range(blocks)] for _ in range(documents)]; answers = {}; lock = threading.Lock(); queue = list(range(documents))
    def work():
        while True:
            with lock:
                if not queue: return
                n = queue.pop()
            artifact = None
            for v in range(1, numbers + 1):
                took, status, answer = upload(s, "TEN-%d" % (2 + n % 590), "long-%d.md" % n, "\n\n".join("Version %d of part %d. %s" % (v, k, x) for k, x in enumerate(texts[n])) + "\n", artifact)
                with lock: answers[status] = answers.get(status, 0) + 1
                if status != 201: say("PASS|an upload answered %s %s" % (status, str(answer)[:200])); break
                artifact = answer["artifact"]["id"]
    threads = [threading.Thread(target=work) for _ in range(12)]
    for x in threads: x.start()
    for x in threads: x.join()
    until(900, lambda: owed().startswith("0 "), 2); ours = "artifact_id in (select id from artifacts where name like 'long-%')"
    sql("set session_replication_role = replica; update artifact_versions set created_at = created_at - interval '2 days' where " + ours)
    sql("update document_block_text_compaction set paused = false, whole_artifact = '00000000-0000-4000-8000-000000000000', whole_block = '~', whole_version = 1")
    say("PASS|switched on after %.0f s|uploads %s|%s" % (time.time() - began, answers, sql("select count(*) || ' texts of 4,096 bytes or more in ' || count(distinct artifact_id) || ' documents, ' || count(*) filter (where exists (select from document_block_texts l where l.artifact_id = t.artifact_id and l.block_id = t.block_id and l.version > t.version)) || ' of them past' from document_block_texts t where octet_length(kept_text) >= 4096 and " + ours)))
def keep_the_pass_at_work(seconds, parts=15):
    """Spreads the pass over the measured time. By itself it would shorten the long texts within minutes, or never reach them behind the copied rows. So at the start of each part of the time it goes to the next 1/16 of the other documents, and then back to where it stood in the copied rows."""
    began = time.time(); place = lambda: sql("select coalesce(whole_artifact::text, '') || '|' || coalesce(whole_block, '') || '|' || coalesce(whole_version, 0) from document_block_text_compaction").split("|")
    go = lambda p: sql("update document_block_text_compaction set whole_artifact = '%s', whole_block = '%s', whole_version = %s where whole_artifact is not null" % tuple(p)); passed = []
    for g in range(parts):
        time.sleep(max(0, began + g * seconds / parts - time.time())); kept = place()
        if not kept[0]: say("PASS|ended by itself in part %d" % g); return
        go(("%x0000000-0000-0000-0000-000000000000" % g if g else "00000000-0000-4000-8000-ffffffffffff", "~", 1)); end = "%x0000000" % (g + 1)
        passed.append(until(seconds / parts - 2, lambda: not place()[0] or place()[0] >= end, 0.5)); go(kept)
    say("PASS|led to %d parts of the other documents|seconds in each %s|now at %s" % (parts, ", ".join("none" if x is None else "%.0f" % x for x in passed), "|".join(place())))
def hour(seconds="3600", uploads="10980", edits="5150", title="hour", binary=None, want="none"):
    seconds, uploads, edits = int(seconds), int(uploads), int(edits); patience = 900 if want == "none" else 90; s = start(title, binary); load = Load(s, 7364); told, series = step_counts(s)
    say("COUNTS|%s|%d series of the two counts|%s" % (title, series, told or "all 0"))
    if os.environ.get("PASS"): long_past_texts(s, *[int(x) for x in os.environ["PASS"].split()])
    warm = time.time()
    threads = [threading.Thread(target=lambda: [load.new() for _ in range(25)]) for _ in range(12)]
    for x in threads: x.start()
    for x in threads: x.join()
    say("WARM|300 documents uploaded in %.0f s|%s" % (time.time() - warm, owed())); report("the first 300", load.done); load.done = []
    probe = load.docs[0]; status, answer = s.call("POST", "/api/v1/artifacts/%s/edits" % probe["id"], {"ops": [{"op": "insert", "after": "end", "markdown": "A first note."}], "summary": "an edit"}, agent=True)
    if status != 200: raise SystemExit("an agent's edit answered %s: %s" % (status, answer))
    say("WARM|no document owes its index after %s s" % until(patience, lambda: owed().startswith("0 "), 2)); holds = Holds(); stop = threading.Event(); big = {}; worst = []
    def watch():
        while not stop.wait(30):
            told, _ = step_counts(s); worst.append(told); say("NOW|uploads and edits answered %d|%s|%s|memory %.2f GiB|counts %s|longest lock %.2f s" % (len(load.done), owed(), "server up" if s.p.poll() is None else "SERVER GONE", (s.memory() or 0) / (1 << 30), told or "all 0", max([x[0] for x in holds.held], default=0)))
    def large():
        """One document of over 2,000 blocks in the measured time, with an agent's edits right behind it."""
        time.sleep(seconds / 4); t = time.time(); doc = load.new(2400); big.update(doc=doc, answered=time.time() - t)
        big["indexed"] = until(patience, lambda: doc["id"] and sql("select count(*) from document_block_versions d where artifact_id = '%s' and version >= 1" % doc["id"]) == "1", 0.5); say("LARGE|%d blocks asked|answered after %.1f s|its index complete %s s after that" % (doc["blocks"], big["answered"], big["indexed"]))
        for n in range(20): status, answer = s.call("POST", "/api/v1/artifacts/%s/edits" % doc["id"], {"ops": [{"op": "insert", "after": "end", "markdown": "Agent %d writes." % n}], "summary": "an edit"}, agent=True); load.note("an edit of the large document", 0, status, answer); time.sleep(2)
        big["again"] = until(patience, lambda: sql("select d.version = (select max(number) from artifact_versions v where v.artifact_id = d.artifact_id) from document_block_versions d where artifact_id = '%s'" % doc["id"]) == "t", 0.5)
        big["stored"] = sql("select (select count(*) from document_blocks where artifact_id = '%s') || ' blocks and ' || (select count(*) from block_refs where artifact_id = '%s') || ' links'" % (doc["id"], doc["id"])); say("LARGE|after 20 edits of an agent its index is complete again after %s s|%s" % (big["again"], big["stored"]))
    for f in (watch, large): threading.Thread(target=f, daemon=True).start()
    if os.environ.get("PASS"): threading.Thread(target=keep_the_pass_at_work, args=(seconds,), daemon=True).start()
    first = counts(); load.run(seconds, uploads, edits, title); report(title, load.done)
    say("END|no document owes its index after %s s|%s" % (until(patience, lambda: owed().startswith("0 "), 2), owed())); until(600, lambda: "again" in big); stop.set(); holds.end(); told, series = step_counts(s); lines = step_lines(s)
    for held, what in sorted(holds.held, reverse=True)[:12]: say("HELD|%.3f s|%s" % (held, what))
    if os.environ.get("PASS"):
        say("PASS|at the end|%s" % sql("select row_to_json(c)::text from document_block_text_compaction c")); said = [x for x in s.text().splitlines() if "block text compaction" in x]
        for line in said[:2] + said[2:][-4:]: say("PASS|%d lines|%s" % (len(said), line[:600]))
        say("PASS|%s" % sql("select count(*) filter (where t.shortened_version is not null) || ' texts shortened, ' || count(*) filter (where octet_length(t.kept_text) >= 4096) || ' of 4,096 bytes or more still whole' from document_block_texts t where t.artifact_id in (select id from artifacts where name like 'long-%')"))
    last = counts()
    for k in ("graph_tuples", "graph_nodes", "document_blocks", "document_block_texts", "block_refs", "refs", "embeddings", "artifact_versions", "events"): say("WROTE|%s|inserted %d, updated %d, deleted %d|%s rows at the end" % ((k,) + tuple(a - b for a, b in zip(last[k][:3], first[k][:3])) + (sql("select reltuples::bigint from pg_class where oid = 'public.%s'::regclass" % k),)))
    for k, v in sorted(last.items()):
        if v[2] > 10000 and k not in ("document_blocks", "block_refs"): say("SHRANK|%s|%d rows deleted since the copy, %d live now" % (k, v[2], v[3]))
    for line in lines[:12]: say("STEP|" + line[:500])
    seen = {}
    for line in s.text().splitlines():
        try: d = json.loads(line)
        except ValueError: d = {"message": line, "severity": "ERROR"} if "panic" in line or "fatal error" in line else {}
        if d.get("severity", d.get("level")) in ("ERROR", "CRITICAL", "WARNING", "WARN"): k = (d.get("message", d.get("msg", ""))[:160], re.sub(r"[0-9a-f-]{36}|[0-9]+", "<n>", str(d.get("error", "")))[:200]); seen[k] = seen.get(k, 0) + 1
    for k, n in sorted(seen.items(), key=lambda x: -x[1])[:14]: say("LOG|%d times|%s" % (n, k))
    bad = [x for x in load.done if x[2] not in (200, 201, 409)]; good = [x for x in load.done if x[2] in (200, 201)]; made = sum(x[0] in ("new document", "new version") for x in good); edited = sum("edit" in x[0] for x in good)
    must = check if want == "none" else lambda name, good, detail="": say("%s, in the control|%s|%s" % ("ok" if good else "not so", name, detail))
    must("the uploads and edits were answered", not bad and made >= 0.97 * uploads and edited >= 0.97 * edits, "%d uploads and %d edits stored, %d refused as out of date, %d other answers" % (made, edited, len(load.done) - len(good) - len(bad), len(bad)))
    must("the document of over 2,000 blocks was indexed", big.get("indexed") is not None and big.get("again") is not None and int((big.get("stored") or "0").split()[0]) > 2000, str({k: v for k, v in big.items() if k != "doc"}))
    check("the server shows both counts", series >= 2, "%d series" % series); check("the server never restarted", s.p.poll() is None)
    if want == "none": check("no step reached its limit, in the count and in the log", not told and not lines and not any(worst), "%s, %d lines" % (told or "all 0", len(lines)))
    else: check("control: the count and the log both name the step", bool(told) and bool(lines), "%s, %d lines" % (told, len(lines)))
    say("MEMORY|highest %.2f GiB" % ((s.memory("VmHWM") or 0) / (1 << 30))); s.stop(); print("RESULT %s" % ("PASS" if not FAILS else "FAIL: " + "; ".join(FAILS)), flush=True)

# Production's rows, read on 2 January 2027 at 02:50Z.
TODAY = {"graph_nodes": 17_050_470, "document_blocks": 10_794_690, "document_block_texts": 28_524_836, "graph_tuples": 78_676_544, "block_refs": 3_196_889, "refs": 4_331_763}
ADDRESS, COPY, TWIN = "TEN-1/filled-md", "'FILL-' || c || '/spec-md'", "('00000000-0000-4000-8000-' || lpad(to_hex(c), 12, '0'))"
def template():
    """One document of 2,100 blocks in three versions, as the server writes it. The fill copies its rows."""
    sql("drop database if exists %s with (force)" % DB, "postgres"); sql("create database %s" % DB, "postgres")
    s = Server("template", DB, BIN); r = random.Random(7364); s.ok("POST", "/api/v1/projects", {"key": "TEN", "name": "Ten times"})
    for n in range(620): s.ok("POST", "/api/v2/issues", {"project": "TEN", "title": "Issue %d %s" % (n, prose(r, 5)), "force": True})
    text = markdown(r, 2100, 600); took, status, answer = upload(s, "TEN-1", "filled.md", text); artifact = answer["artifact"]["id"]
    for n in (2, 3): text = reworded(r, text, 0.8); took, status, answer = upload(s, "TEN-1", "filled.md", text, artifact); say("TEMPLATE|version %d|%s in %.2f s" % (n, status, took))
    say("TEMPLATE|its index is complete after %s s" % until(300, lambda: owed().startswith("0 "))); time.sleep(20); s.stop(); return artifact
def rows_of(table, artifact):
    if table in ("document_blocks", "document_block_texts", "block_refs"): return "artifact_id = '%s'" % artifact
    if table == "graph_nodes": return "id = '%s' or id like '%s#%%'" % (ADDRESS, ADDRESS)
    if table == "graph_tuples": return "from_id = '%s' or from_id like '%s#%%' or to_id like '%s#%%'" % (ADDRESS, ADDRESS, ADDRESS)
    return "from_id = '%s' or from_id like '%s#%%' or from_id = '%s'" % (ADDRESS, ADDRESS, artifact)
def at_once(statements, sessions, title):
    """Runs each statement in a session of its own, so many at a time."""
    queue, lock, broken = list(statements), threading.Lock(), []
    def work():
        while not broken:
            with lock:
                if not queue: return
                name, text = queue.pop(0)
            t = time.time()
            try: sql(text)
            except SystemExit as e: broken.append(str(e)); return
            if name: say("%s|%s|%.0f s" % (title, name, time.time() - t))
    threads = [threading.Thread(target=work) for _ in range(sessions)]
    for x in threads: x.start()
    for x in threads: x.join()
    if broken: raise SystemExit("%s: %s" % (title, broken[0]))
def sizes(title, tables=None):
    for line in sql("select relname, reltuples::bigint, pg_size_pretty(pg_table_size(c.oid)), pg_size_pretty(pg_indexes_size(c.oid)) from pg_class c where relname in ('%s') and relkind = 'r' order by 1" % "','".join(tables or TODAY)).split("\n"): say("SIZE|%s|%s" % (title, line))
    say("SIZE|%s|the database %s, the log %s" % (title, sql("select pg_size_pretty(pg_database_size(current_database()))"), sql("select pg_size_pretty(sum(size)) from pg_ls_waldir()")))
def fill(times="1", writers="16", builders="4", workers="6", memory="6GB"):
    """times production's rows of today in the tables of the server's own steps, as copies of the template's rows."""
    times, began = float(times), time.time(); artifact = template(); tables = {}
    for name, value in (("max_wal_size", "100GB"), ("checkpoint_timeout", "30min"), ("autovacuum", "off"), ("max_parallel_maintenance_workers", workers)): sql("alter system set %s = '%s'" % (name, value), "postgres")
    sql("select pg_reload_conf()", "postgres")
    for t in TODAY:
        sql("create schema if not exists fill"); sql("create table fill.%s as select * from public.%s where %s" % (t, t, rows_of(t, artifact))); rows = int(sql("select count(*) from fill.%s" % t))
        if not rows: say("TEMPLATE|%s has no rows of the document" % t); continue
        into, values = [], []
        for line in sql("select attname, format_type(atttypid, atttypmod), attgenerated <> '' or attidentity <> '' or coalesce(pg_get_expr(d.adbin, d.adrelid), '') like 'nextval%%' from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum where attrelid = 'public.%s'::regclass and attnum > 0 and not attisdropped order by attnum" % t).split("\n"):
            column, kind, own = line.split("|")
            if own == "t": continue
            held = '"%s"' % column; value = "s.%s" % held; has = lambda x: int(sql("select count(*) from fill.%s where %s::text like '%%%s%%'" % (t, held, x)))
            if kind == "uuid" and has(artifact): value = TWIN + "::uuid"
            elif column == "project_key": value = "case when s.project_key is null then null else 'FILL' || c % 40 end"
            elif column == "source_event": value = "case when s.source_event = 0 then 0 else s.source_event - c::bigint * 100000 end"
            elif kind == "text" or kind.startswith("character"):
                if has(ADDRESS): value = "replace(%s, '%s', %s)" % (value, ADDRESS, COPY)
                if has(artifact): value = "replace(%s, '%s', %s)" % (value, artifact, TWIN)
                if column == "to_id": value = "case when s.to_kind = 'issue' then 'F' || c / 10 || substr(s.to_id, 4) when s.to_kind in ('person', 'session') then s.to_id || '-' || c % 500 else " + value + " end"
            elif has(ADDRESS) or has(artifact): value = "replace(replace(%s::text, '%s', %s), '%s', %s)::%s" % (value, ADDRESS, COPY, artifact, TWIN, kind)
            into.append(held); values.append(value)
        tables[t] = (rows, max(1, round(TODAY[t] * times / rows)), into, values); say("TEMPLATE|%s|%d rows, %.2f for each block|%d copies|changed %s" % (t, rows, rows / 2100, tables[t][1], [v for v in values if not v.startswith("s.")]))
    for line in sql("select format('%s %s %s: %s, to %s targets', from_kind, kind, to_kind, count(*), count(distinct to_id)) from fill.graph_tuples group by from_kind, kind, to_kind order by count(*) desc limit 25").split("\n"): say("TEMPLATE|" + line)
    always = sql("select format('alter table %s ', tgrelid::regclass), quote_ident(tgname) from pg_trigger where tgenabled = 'A' and not tgisinternal and tgrelid::regclass::text in ('" + "','".join(tables) + "')").split("\n"); always = [x.split("|") for x in always if x]
    for table, trigger in always: sql("%s disable trigger %s" % (table, trigger))
    indexes = [x.split("|", 2) for x in sql("select t.relname, c.relname, pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid join pg_class t on t.oid = i.indrelid where t.relnamespace = 'public'::regnamespace and t.relname in ('%s') and not exists (select from pg_constraint k where k.conindid = i.indexrelid)" % "','".join(tables)).split("\n")]
    for _, name, _ in indexes: sql("drop index public.%s" % name)
    say("FILL|%d indexes wait until the rows are in, %d triggers are off" % (len(indexes), len(always))); step = 25
    for t, (rows, copies, into, values) in tables.items():
        at = time.time(); at_once([("", "begin; set local session_replication_role = replica; set local synchronous_commit = off; insert into public.%s (%s) select %s from generate_series(%d, %d) c cross join fill.%s s; commit" % (t, ", ".join(into), ", ".join(values), a, min(copies, a + step - 1), t)) for a in range(1, copies + 1, step)], int(writers), "ROWS")
        say("ROWS|%s|%d copies of %d|%.0f s" % (t, copies, rows, time.time() - at))
    at = time.time(); order = {"graph_tuples": 0, "graph_nodes": 1, "document_block_texts": 2, "document_blocks": 3}; indexes.sort(key=lambda x: order.get(x[0], 9))
    at_once([(name, "set maintenance_work_mem = '%s'; set synchronous_commit = off; %s" % (memory, text)) for _, name, text in indexes], int(builders), "INDEX"); say("INDEX|all %d in %.0f s" % (len(indexes), time.time() - at))
    for table, trigger in always: sql("%s enable always trigger %s" % (table, trigger))
    at = time.time(); at_once([(t, "set maintenance_work_mem = '2GB'; vacuum (freeze, analyze, parallel 4) public.%s" % t) for t in sorted(tables, key=lambda t: order.get(t, 9))], 6, "VACUUM"); sql("drop schema fill cascade")
    for name in ("max_wal_size", "checkpoint_timeout", "autovacuum", "max_parallel_maintenance_workers"): sql("alter system reset %s" % name, "postgres")
    sql("alter system set max_wal_size = '8GB'", "postgres"); sql("alter system set wal_compression = 'lz4'", "postgres"); sql("select pg_reload_conf()", "postgres"); sql("checkpoint"); say("VACUUM|all, and a checkpoint|%.0f s" % (time.time() - at)); sizes("filled")
    say("FILLED|%g times production's rows in %.0f s|%s" % (times, time.time() - began, sql("select string_agg(name || '=' || setting, ' ') from pg_settings where name in ('file_copy_method','wal_level','fsync','full_page_writes','synchronous_commit','shared_buffers','max_wal_size','wal_compression','server_version')")))
def copy(name, source="filled"):
    """Another database with the same rows, which shares the blocks of the source on this disk."""
    if sql("select count(*) from pg_database where datname = '%s'" % source, "postgres") != "1": raise SystemExit("no database %s to copy" % source)
    t = time.time(); sql('drop database if exists "%s" with (force)' % name, "postgres"); sql('create database "%s" template "%s" strategy file_copy' % (name, source), "postgres"); say("COPY|%s of %s|%.1f s" % (name, source, time.time() - t))
def keep(name="filled"): sql('drop database if exists "%s" with (force)' % name, "postgres"); sql('alter database "%s" rename to "%s"' % (DB, name), "postgres"); say("KEPT|%s" % name)
# Production's rows, read on 2 January 2027 at 07:46Z, of each other table that the load touches and that holds over 100,000 rows there, and of issues and asks.
OTHERS = {"artifacts": 531_090, "artifact_versions": 1_722_531, "artifact_version_forms": 1_225_362, "artifact_version_counts": 531_090, "document_indexed_versions": 1_169_494, "document_block_versions": 189_024,
    "question_version_revisions": 833_407, "question_document_revisions": 329_108, "reference_excerpt_freshness": 171_297, "document_search": 171_297, "doc_updates": 171_547, "events": 7_628_041, "event_delivery_state": 7_617_226,
    "issues": 30_778, "issue_sessions": 241_898, "search_items": 1_474_651, "search_items_bm25_terms": 211_436, "search_text_versions": 1_557_690, "embedding_window_states": 1_454_000, "write_suggestions": 108_583,
    "comments": 1_195_339, "comment_blocks": 5_325_695, "comment_block_texts": 5_503_934, "comment_block_refs": 2_968_670, "comment_block_state": 1_200_715, "comment_list_marks": 360_768, "asks": 23_797, "ask_blocks": 95_433, "ask_block_texts": 108_657, "ask_block_state": 23_797}
MADE = {"embeddings": 9_027_141, "search_upkeep_window_ages": 9_021_418, "search_word_counts": 20_393_650, "search_term_stats": 20_360_480, "file_text": 340_021, "search_text_versions_spec": 142_218}
SHORT = {("artifact_versions", "markdown"): "left(s.markdown, 200)", ("artifact_versions", "search"): "coalesce(to_tsvector('simple', left(s.markdown, 100)), ''::tsvector)", ("search_items", "text"): "left(s.text, 200)", ("search_items", "search"): "case when c % 10 = 0 then s.search else to_tsvector('simple', left(s.text, 100)) end",
    ("event_delivery_state", "published_at"): "coalesce(s.published_at, now())", ("document_block_versions", "windows_owed_at"): "null::timestamptz", ("document_block_versions", "store_owed_at"): "null::timestamptz",
    ("events", "project_key"): "case when s.project_key is null then null else 'FILL' || c end", ("issues", "number"): "c * 1000 + s.number"}
def columns_of(t):
    for line in sql("select attname, format_type(atttypid, atttypmod), attgenerated <> '' or attidentity = 'a' from pg_attribute where attrelid = 'public.%s'::regclass and attnum > 0 and not attisdropped order by attnum" % t).split("\n"):
        name, kind, own = line.split("|")
        if own == "f": yield name, kind
def more(times="10", writers="20", builders="6", workers="4", memory="4GB", only=""):
    """times production's rows in the other tables too: rows that the server writes for a short load, copied. Runs on a copy of a filled database."""
    times, began = float(times), time.time(); s = Server("more", DB, BIN); say("MORE|the server is healthy after %.0f s" % (time.time() - s.born)); load = Load(s, 1202, prefix="base"); r = random.Random(1202)
    template = sql("select id from artifacts where slug = 'filled' limit 1") or sql("select id from artifacts where name = 'filled.md' limit 1"); say("MORE|the filled document is %s" % template)
    threads = [threading.Thread(target=lambda: [load.new() for _ in range(25)]) for _ in range(12)]
    for x in threads: x.start()
    for x in threads: x.join()
    load.run(60, 300, 200, "more"); answers = {}
    for n in range(300):
        text = "%s See TEN-%d.\n\n- %s\n- %s TEN-%d\n\n%s" % (prose(r, 12), r.randrange(2, 600), prose(r, 6), prose(r, 5), r.randrange(2, 600), prose(r, 20)); status, answer = s.call("POST", "/api/v1/issues/TEN-%d/comments" % r.randrange(2, 600), {"body": text}, agent=n % 2 == 0); answers[("comment", status)] = answers.get(("comment", status), 0) + 1
        if n % 5 == 0: status, answer = s.call("POST", "/api/v1/issues/TEN-%d/asks" % r.randrange(2, 600), {"question": prose(r, 9) + "?"}, agent=True); answers[("ask", status)] = answers.get(("ask", status), 0) + 1
        if status not in (200, 201): say("MORE|%s %s" % (status, str(answer)[:200]))
    say("MORE|%s" % answers); report("more", load.done); until(600, lambda: owed().startswith("0 "), 2); time.sleep(45); s.stop(); say("MORE|the server wrote its rows, %.0f s" % (time.time() - began))
    lo, hi = [int(x) for x in sql("select min(id), max(id) from events").split("|")]; step = hi - lo + 1_000_000; tables = {}; sql("drop schema if exists fill cascade"); sql("create schema fill"); pad = lambda v: "regexp_replace(regexp_replace(%s, 'TEN-([0-9])\\M', 'TEN-00\\1', 'g'), 'TEN-([0-9]{2})\\M', 'TEN-0\\1', 'g')" % v
    for t, want in OTHERS.items():
        if only and t not in only.split(","): continue
        sql("create table fill.%s as select * from public.%s" % (t, t)); rows = int(sql("select count(*) from fill.%s" % t))
        if not rows: say("MORE|NO ROWS of %s" % t); continue
        into, values, changed = [], [], set()
        for name, kind in columns_of(t):
            held = '"%s"' % name; value = "s." + held; number = lambda where: int(sql("select count(*) from fill.%s where %s" % (t, where)))
            if (t, name) in SHORT: value = SHORT[t, name]; changed |= {name} if name in ("project_key", "number") else set()
            elif kind == "uuid" and number("%s is not null" % held): value = "case when s.%s = '%s' then %s::uuid else md5(s.%s::text || c)::uuid end" % (held, template, TWIN, held); changed.add(name)
            elif kind == "bigint" and number("%s between %d and %d" % (held, lo, hi)): value = "case when s.%s between %d and %d then s.%s - c::bigint * %d else s.%s end" % (held, lo, hi, held, step, held); changed.add(name)
            elif kind == "text":
                if number("%s like '%%TEN-%%'" % held): sql("update fill.%s set %s = %s where %s like '%%TEN-%%'" % (t, held, pad(held), held)); value = "replace(%s, 'TEN-', 'FILL' || c %% 40 || '-' || c)" % value; changed.add(name)
                if number("%s ~ '^[0-9a-f]{8}-[0-9a-f]{4}-'" % held): value = "case when s.%s ~ '^[0-9a-f]{8}-[0-9a-f]{4}-' then case when left(s.%s, 36) = '%s' then %s else md5(left(s.%s, 36) || c)::uuid::text end || substr(s.%s, 37) else %s end" % (held, held, template, TWIN, held, held, value); changed.add(name)
                if number("%s ~ '^[a-z_]+/[0-9a-f]{8}-[0-9a-f]{4}-'" % held): value = "case when s.%s ~ '^[a-z_]+/[0-9a-f]{8}-[0-9a-f]{4}-' then split_part(s.%s, '/', 1) || '/' || md5(left(substr(s.%s, strpos(s.%s, '/') + 1), 36) || c)::uuid::text || substr(s.%s, strpos(s.%s, '/') + 37) else %s end" % (held, held, held, held, held, held, value); changed.add(name)
                if number("%s = 'TEN'" % held): value = "case when s.%s = 'TEN' then 'FILL' || c %% 40 else %s end" % (held, value)
            elif t == "events" and name == "payload": value = "case when s.payload ? 'write_id' then jsonb_set(s.payload, '{write_id}', to_jsonb(md5((s.payload ->> 'write_id') || c)::uuid::text)) else s.payload end"
            into.append(held); values.append(value)
        for line in sql("select pg_get_indexdef(i.indexrelid), coalesce((select string_agg(a.attname, ',') from pg_attribute a where a.attrelid = i.indrelid and a.attnum = any (i.indkey)), '') from pg_index i where i.indrelid = 'public.%s'::regclass and i.indisunique" % t).split("\n"):
            if not line: continue
            text, names = line.rsplit("|", 1)
            if names and not changed & set(names.split(",")) and number(" and ".join('"%s" is not null' % x for x in names.split(","))): raise SystemExit("MORE|%s: no column of %s changes from copy to copy; changed are %s" % (t, text, sorted(changed)))
        copies = max(1, -int(-want * times // rows)); copies = tables["artifacts"][1] if t == "document_block_versions" and "artifacts" in tables else copies
        tables[t] = (rows, copies, into, values); say("MORE|%s|%d rows, %d copies, changes %s" % (t, rows, tables[t][1], ", ".join(sorted(changed))))
    for t in ("embeddings", "search_upkeep_window_ages"):
        if not only or t in only.split(","): sql("create table if not exists fill.windows as select *, row_number() over () as n from embedding_queue")
    made = {} if only and not set(only.split(",")) & set(MADE) else {t: n for t, n in MADE.items() if not only or t in only.split(",")}
    rows = int(sql("select count(*) from fill.windows", quiet=True) or 1); id_of = "case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-' then md5(left(s.id, 36) || c)::uuid::text || substr(s.id, 37) else s.id || '-' || c end"; batches = {}
    for t, want in made.items():
        n = int(want * times); each = 400_000
        if t == "embeddings": batches[t] = ["insert into public.embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, created_at, pending_since, project_key) select s.kind, %s, left(s.text_snapshot, 60), s.content_hash, s.content_hash, 'filled', now(), now(), now(), 'FILL' || c %% 40 from generate_series(%d, %d) c cross join fill.windows s" % (id_of, a, min(a + 39, n // rows + 1)) for a in range(1, n // rows + 2, 40)]
        elif t == "search_upkeep_window_ages": batches[t] = ["insert into public.search_upkeep_window_ages (kind, id, model, written_at) select s.kind, %s, 'filled', now() from generate_series(%d, %d) c cross join fill.windows s" % (id_of, a, min(a + 39, n // rows + 1)) for a in range(1, n // rows + 2, 40)]
        else:
            what = {"search_word_counts": "(project_key, word, items) select 'FILL' || c % 40, 'w' || c / 40, 1 + c % 7", "search_term_stats": "(project_key, lexeme, ndoc) select 'FILL' || c % 40, 'w' || c / 40, 1 + c % 7",
                "file_text": "(artifact_id, number, state, text, owed_at, failures, project_key) select md5('file' || c)::uuid, 1, 'text', 'a file with a short text', now(), 0, 'FILL' || c % 40", "search_text_versions_spec": "(id, event_seq, spec_vector, fill_token, project_key) select 'FILL' || c % 40 || '-' || c, 1, 'row', md5('spec' || c)::uuid, 'FILL' || c % 40"}[t]
            batches[t] = ["insert into public.%s %s from generate_series(%d, %d) c" % (t, what, a, min(a + each - 1, n)) for a in range(1, n + 1, each)]
    for t, (rows, copies, into, values) in tables.items():
        at_a_time = max(1, 100_000 // rows); batches[t] = ["insert into public.%s (%s) select %s from generate_series(%d, %d) c cross join fill.%s s" % (t, ", ".join(into), ", ".join(values), a, min(copies, a + at_a_time - 1), t) for a in range(1, copies + 1, at_a_time)]
    refused = []
    for t, (rows, copies, into, values) in tables.items():
        try: sql("begin; set local session_replication_role = replica; insert into public.%s (%s) select %s from (values (1), (2), (%d)) v(c) cross join fill.%s s; rollback" % (t, ", ".join(into), ", ".join(values), max(3, copies), t))
        except SystemExit as e: refused.append("%s: %s" % (t, str(e)[-500:]))
    for t in made:
        try: sql("begin; set local session_replication_role = replica; %s; rollback" % batches[t][0])
        except SystemExit as e: refused.append("%s: %s" % (t, str(e)[-500:]))
    if refused: raise SystemExit("\n".join(refused))
    say("MORE|a copy of each table is accepted")
    for name, value in (("max_wal_size", "100GB"), ("checkpoint_timeout", "30min"), ("autovacuum", "off"), ("max_parallel_maintenance_workers", workers)): sql("alter system set %s = '%s'" % (name, value), "postgres")
    sql("select pg_reload_conf()", "postgres"); names = "','".join(batches)
    held = ['"%s"' % x for x, _ in columns_of("projects")]
    sql("set session_replication_role = replica; insert into projects (%s) select %s from projects p cross join generate_series(0, 39) c cross join lateral jsonb_populate_record(p, jsonb_build_object('key', 'FILL' || c, 'name', 'Filled ' || c)) r where p.key = 'TEN'" % (", ".join(held), ", ".join("r." + x for x in held)))
    always = [x.split("|") for x in sql("select format('alter table %s ', tgrelid::regclass), quote_ident(tgname) from pg_trigger where tgenabled = 'A' and not tgisinternal and tgrelid::regclass::text in ('" + names + "')").split("\n") if x]
    for table, trigger in always: sql("%s disable trigger %s" % (table, trigger))
    indexes = [x.replace(chr(1), chr(10)).split("|", 2) for x in sql("select t.relname, c.relname, replace(pg_get_indexdef(i.indexrelid), chr(10), chr(1)) from pg_index i join pg_class c on c.oid = i.indexrelid join pg_class t on t.oid = i.indrelid where t.relnamespace = 'public'::regnamespace and t.relname in ('%s') and not exists (select from pg_constraint k where k.conindid = i.indexrelid)" % names).split("\n")]
    for _, name, _ in indexes: sql("drop index public.%s" % name)
    say("MORE|%d indexes wait until the rows are in, %d triggers are off" % (len(indexes), len(always)))
    for t, work in batches.items():
        at = time.time(); at_once([("", "begin; set local session_replication_role = replica; set local synchronous_commit = off; %s; commit" % x) for x in work], int(writers), "ROWS"); say("ROWS|%s|%d statements|%.0f s" % (t, len(work), time.time() - at))
    size = dict(x.split("|") for x in sql("select relname, pg_table_size(oid) from pg_class where relname in ('%s')" % names).split("\n")); indexes.sort(key=lambda x: -int(size[x[0]]))
    at = time.time(); at_once([(name, ("set max_parallel_maintenance_workers = 0; set maintenance_work_mem = '64MB'; set synchronous_commit = off; %s" % text) if " USING hnsw " in text else "set maintenance_work_mem = '%s'; set synchronous_commit = off; %s" % (memory, text)) for _, name, text in indexes], int(builders), "INDEX"); say("INDEX|all %d in %.0f s" % (len(indexes), time.time() - at))
    for table, trigger in always: sql("%s enable always trigger %s" % (table, trigger))
    at = time.time(); at_once([(t, "set maintenance_work_mem = '2GB'; vacuum (freeze, analyze, parallel 4) public.%s" % t) for t in sorted(batches, key=lambda t: -int(size[t]))], 6, "VACUUM"); sql("drop schema fill cascade")
    for name in ("max_wal_size", "checkpoint_timeout", "autovacuum", "max_parallel_maintenance_workers"): sql("alter system reset %s" % name, "postgres")
    sql("alter system set max_wal_size = '8GB'", "postgres"); sql("alter system set wal_compression = 'lz4'", "postgres"); sql("select pg_reload_conf()", "postgres"); sql("checkpoint"); say("VACUUM|all, and a checkpoint|%.0f s" % (time.time() - at)); sizes("full", list(TODAY) + list(batches))
    say("FILLED|%g times production's rows in %d more tables in %.0f s" % (times, len(batches), time.time() - began))
def migrate(binary=None, idle="600"):
    """Starts a newer server on a copy of a filled database: how long its migrations take, and what it writes afterwards while nobody calls it."""
    versions = lambda: set(sql("select version from schema_migrations order by 1").split("\n")); had = versions(); began = time.time(); seen = {}; idle = int(idle)
    s = Server("migrate", DB, binary or BIN, wait=False, DISPATCH_TEST_MEMORY_LIMIT_BYTES=str(24 << 30), DISPATCH_OPEN_DOCUMENTS_LIMIT=str(8 << 30), GOMAXPROCS="8")
    while True:
        if s.p.poll() is not None: raise SystemExit("the server exited %s after %.0f s:\n%s" % (s.p.returncode, time.time() - began, s.text()[-4000:]))
        now = time.time() - began
        for q in (sql(r"select left(regexp_replace(query, '\s+', ' ', 'g'), 150) from pg_stat_activity where datname = current_database() and state = 'active' and backend_type = 'client backend' and pid <> pg_backend_pid()", quiet=True) or "").split("\n"):
            if q: seen.setdefault(q, [now, now])[1] = now
        try:
            if urllib.request.urlopen(s.url("/healthz"), timeout=5).status == 200: break
        except (urllib.error.URLError, ConnectionError, TimeoutError): pass
        if now > 7200: raise SystemExit("no health in 7200 s\n" + s.text()[-4000:])
        time.sleep(0.5)
    say("MIGRATED|healthy after %.1f s|new migrations %s" % (time.time() - began, ", ".join(sorted(versions() - had)) or "none"))
    for q, (a, b) in sorted(seen.items(), key=lambda x: x[1][0] - x[1][1])[:16]: say("MIGRATED|seen from %.0f s to %.0f s|%s" % (a, b, q))
    first = counts(); wal = sql("select pg_current_wal_lsn()"); seen = {}; end = time.time() + idle
    while time.time() < end:
        for line in (sql(r"select pid || '|' || left(regexp_replace(query, '\s+', ' ', 'g'), 130) from pg_stat_activity where datname = current_database() and state = 'active' and backend_type = 'client backend' and pid <> pg_backend_pid()", quiet=True) or "").split("\n"):
            if line: q = line.split("|", 1)[1]; seen[q] = seen.get(q, 0) + 1
        time.sleep(1)
    say("IDLE|%d s with no call|%s of log written" % (idle, sql("select pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), '%s'))" % wal))); delta("idle", first)
    for q, n in sorted(seen.items(), key=lambda x: -x[1])[:16]: say("IDLE|seen in %d looks|%s" % (n, q))
    told = {}
    for line in s.text().splitlines():
        try: d = json.loads(line)
        except ValueError: continue
        k = (d.get("severity"), d.get("message", "")[:150]); n, _ = told.get(k, (0, "")); told[k] = (n + 1, str({x: y for x, y in d.items() if x not in ("time", "severity", "message")})[:260])
    for k, (n, last) in sorted(told.items(), key=lambda x: -x[1][0])[:40]: say("LOG|%d times|%s|%s|last %s" % (n, k[0], k[1], last))
    for row in (sql("select row_to_json(c)::text from document_block_text_compaction c", quiet=True) or "").split("\n"): say("PASS|%s" % row)
    s.stop(); sql("checkpoint", "postgres"); print("RESULT MIGRATED", flush=True)
MODES = {"migrate": migrate, "look": look, "more": more, "hour": hour, "fill": fill, "copy": copy, "keep": keep}
if __name__ == "__main__": MODES[sys.argv[1]](*sys.argv[2:])
