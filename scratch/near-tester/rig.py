"""A Dispatch server of one binary on a database of its own, where both columns of user_threads may be empty."""
import json, os, re, socket, subprocess, threading, time, urllib.error, urllib.request, uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

TMP = os.path.join(os.environ["TMPDIR"], "tester", "rigs")
ADMIN = os.environ["LEGION_TEST_PG_DSN"]
ALICE, BOB, CAROL, DAVE = ("%s@example.com" % n for n in ("alice", "bob", "carol", "dave"))
TOKEN = "tester-synthetic-token"


class Listener(BaseHTTPRequestHandler):
    session = {"session_id": "s1", "title": "planner", "dir": "/w", "machine_id": "m1", "roles": [], "state": "live",
               "capabilities": ["aside", "btw", "steer"]}
    def log_message(self, *a): pass
    def reply(self, code, body):
        raw = json.dumps(body).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw))); self.end_headers(); self.wfile.write(raw)
    def do_GET(self):
        path = self.path.split("?")[0]; live = {**self.session, "last_seen": int(time.time() * 1000)}
        if path == "/v1/registry/s1": return self.reply(200, live)
        if path == "/v1/sessions": return self.reply(200, [live])
        if path == "/v1/interests/": return self.reply(200, [])
        return self.reply(404, {"error": "not found"})
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.reply(200, {"event_id": "e1", "envelope_id": "e1", "recipient": "s1", "state": "sent"})


def sql(dsn, text, **var):
    args = ["psql", dsn, "-XqAt", "-v", "ON_ERROR_STOP=1"]
    for k, v in var.items(): args += ["-v", f"{k}={v}"]
    done = subprocess.run(args, input=text, text=True, capture_output=True)
    if done.returncode: raise RuntimeError(done.stderr + "\n" + text)
    return done.stdout.strip()


def port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0)); return s.getsockname()[1]


class Rig:
    def __init__(self, binary, name, loosen=True, fresh=True):
        self.binary, self.name, self.db = binary, name, "tester_10516_" + name
        self.dsn = re.sub(r"/[^/?]+(\?|$)", "/" + self.db + r"\1", ADMIN)
        if fresh:
            sql(ADMIN, f"drop database if exists {self.db} with (force)"); sql(ADMIN, f"create database {self.db}")
        self.home = os.path.join(TMP, name); os.makedirs(self.home, exist_ok=True)
        self.start()
        if loosen: self.loosen()
        if fresh and os.environ.get('RIG_SQL'): print('      rig:', sql(self.dsn, os.environ['RIG_SQL']))

    def loosen(self):
        sql(self.dsn, "alter table user_threads alter column read_through drop not null, alter column project_key drop not null")

    def start(self):
        self.listener = ThreadingHTTPServer(("127.0.0.1", 0), Listener)
        threading.Thread(target=self.listener.serve_forever, daemon=True).start()
        p = port(); self.base = f"http://127.0.0.1:{p}"
        secret = os.path.join(self.home, "listener-token")
        with open(secret, "w") as f: f.write("synthetic")
        os.chmod(secret, 0o600)
        env = {"PATH": os.environ["PATH"], "HOME": self.home, "TMPDIR": self.home, "DATABASE_URL": self.dsn,
               "DISPATCH_AGENT_TOKEN": TOKEN, "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
               "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(p), "DISPATCH_WEB_DIST": self.home,
               "DISPATCH_NATS_DISABLED": "1", "DISPATCH_SERVER_URL": self.base,
               "ENVOY_URL": f"http://127.0.0.1:{self.listener.server_port}", "ENVOY_ACCOUNT_TOKEN_FILE": secret, **json.loads(os.environ.get("RIG_ENV", "{}"))}
        self.logpath = os.path.join(self.home, os.path.basename(self.binary) + ".log"); self.log = open(self.logpath, "a")
        self.server = subprocess.Popen([self.binary], env=env, cwd=self.home, stdout=self.log, stderr=self.log)
        for _ in range(1800):
            if self.server.poll() is not None: raise RuntimeError("the server ended: " + "".join([l for l in open(self.logpath) if '"severity":"ERROR"' in l][-2:])[:1500])
            try:
                if urllib.request.urlopen(self.base + "/healthz", timeout=5).status == 200: return
            except Exception: time.sleep(0.3)
        raise RuntimeError("no answer from the server: " + self.logpath)

    def filled(self):
        """Wait for the end of the key fill of a fresh database. A migration of another change refuses to run beside one that has begun."""
        self.sql("update key_fill_control set duty = 1, wal_bytes_per_second = 1::bigint << 40")
        for _ in range(900):
            if self.sql("select count(*) from key_fills where done_at is null and (started_at is not null or not (select paused from key_fill_control))") == "0": return
            time.sleep(0.5)
        raise RuntimeError("the key fill did not end: " + self.sql("select string_agg(table_name, ', ') from key_fills where done_at is null"))

    def errors(self):
        """The errors in the log, but for two that other changes bring: no recount of the search has ended, and an index of production's build on a table that main has dropped."""
        return [l[:500] for l in open(self.logpath) if '"severity":"ERROR"' in l and "search coverage not reported" not in l and "ci_merged_head_runs_pull_request" not in l]

    def stop(self):
        self.server.terminate(); self.server.wait(60); self.listener.shutdown()

    def close(self):
        self.stop(); sql(ADMIN, f"drop database if exists {self.db} with (force)")

    def sql(self, text, **var): return sql(self.dsn, text, **var)

    def send(self, method, path, body=None, who=None):
        headers = {"Content-Type": "application/json", "Idempotency-Key": str(uuid.uuid4())}
        if who: headers["X-Dispatch-User"] = who
        else:
            headers["Authorization"] = "Bearer " + TOKEN
            if body is not None: body = {**body, "actor": {"kind": "session", "id": "s1"}}
        request = urllib.request.Request(self.base + path, method=method, headers=headers, data=None if body is None else json.dumps(body).encode())
        try:
            with urllib.request.urlopen(request, timeout=90) as r: return r.status, r.read().decode()
        except urllib.error.HTTPError as e: return e.code, e.read().decode()

    def ok(self, method, path, body=None, who=None):
        code, raw = self.send(method, path, body, who)
        if code >= 300: raise RuntimeError(f"{method} {path} as {who}: {code} {raw[:600]}")
        return json.loads(raw) if raw else None

    def people(self):
        for key in ("OPEN", "HID"):
            self.ok("POST", "/api/v1/projects", {"key": key, "name": key.title(), "default_assignee": ALICE}, ALICE)
        for who in (BOB, CAROL, DAVE): self.ok("GET", "/api/v2/me/inbox", None, who)
        self.sql("""insert into session_projects (session_id, project_key) values ('s1', 'OPEN') on conflict do nothing;
            insert into session_owners (session_id, login) values ('s1', 'alice@example.com') on conflict do nothing;
            insert into session_projects_filled default values on conflict do nothing;""")
        self.issue = {k: self.ok("POST", "/api/v1/issues", {"project": k, "title": f"The {k} list", "force": True}, ALICE)["key"] for k in ("OPEN", "HID")}
        self.doc = self.ok("POST", "/api/v1/projects/OPEN/artifacts", {"name": "runbook.md", "content": "# R\n\nStep.\n"}, ALICE)["artifact"]["id"]

    def now(self): return self.sql("select to_char(clock_timestamp() at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")

    def comment(self, who, text, where="issue", project="OPEN", **fields):
        path = f"/api/v2/issues/{self.issue[project]}" if where == "issue" else f"/api/v2/artifacts/{self.doc}"
        return self.ok("POST", path + "/comments", {"body": text, **fields}, who)

    def ask(self, who, text, where="issue", project="OPEN", **fields):
        path = f"/api/v2/issues/{self.issue[project]}" if where == "issue" else f"/api/v2/artifacts/{self.doc}"
        return self.ok("POST", path + "/asks", {"question": text, **fields}, who)["id"]

    def talk(self, who, text):
        root = self.ok("POST", "/api/v1/agents/s1/messages", {"body": text, "delivery": "aside"}, who)["id"]
        for _ in range(240):
            code, raw = self.send("POST", f"/api/v1/messages/{root}/reply?follow_up=true", {"attempt": 1, "body": "It burns."})
            if code == 201: return root, json.loads(raw)["id"]
            time.sleep(0.25)
        raise RuntimeError("no reply to the conversation: " + raw)

    def snooze_alone(self, who, kind, thread):
        table = {"ask": "asks", "comment": "comments", "message": "messages"}[kind]
        artifact = "null::uuid" if kind == "message" else "case when r.issue_key is null then r.artifact_id end"
        got = self.sql(f"""with made as (insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id)
            select :'login', r.id, :'kind', coalesce(i.project_key, a.project_key), r.issue_key, {artifact}
            from {table} r left join issues i on i.key = r.issue_key left join artifacts a on a.id = {'null' if kind == 'message' else 'r.artifact_id'}
            where r.id = :'thread' returning 1) select count(*) from made""", login=who, kind=kind, thread=thread)
        if got != "1": raise RuntimeError(f"planted {got} rows")

    def conversation_row(self, who, root, state):
        got = self.sql("""with made as (insert into user_threads (login, thread_id, kind, read_through, replied_at, last_reply_id, dismissed_at)
            select :'login', r.in_reply_to, 'message', r.created_at + case when :'state' = 'unread' then -1 else 1 end * interval '1 ms',
                   r.created_at, r.id, case when :'state' = 'dismissed' then clock_timestamp() end
            from messages r where r.in_reply_to = :'root' order by r.created_at desc limit 1 returning 1) select count(*) from made""", login=who, root=root, state=state)
        if got != "1": raise RuntimeError(f"planted {got} rows")

    def row(self, who, thread):
        raw = self.sql("select to_jsonb(u) from user_threads u where login = :'l' and thread_id = :'t'", l=who, t=thread)
        return json.loads(raw) if raw else None
