#!/usr/bin/env python3
"""INFRA-6331 c-controller-inbound rig at H.

Starts, from binaries and plugin packs built from H in a build Job: natsd (JetStream), fixturebuckets,
dev-oidc-issuer, two Envoy listeners (`shared` for sessions, `dispatch` for Dispatch, as
scripts/e2e/envoy-session-delivery.sh arranges them), Dispatch (envoy-dispatch -tags testhooks) on a
scratch PostgreSQL database, a stand-in Legion daemon (controller registration only; it publishes
nothing) and a stand-in model that records every request body. Then a daemon-launched controller
session: Oh My Pi in RPC mode with the packed pi-envoy and pi-legion, LEGION_CONTROLLER=1, its
role legion-ctl-controller claimed on listener `shared`.

It sends uniquely marked inputs, reads the session's transcript, every model request, the
notification stream and Dispatch's event rows, and writes readings.json. verify.py judges them.

Feed cards: the checkout has no Go writer of controller.feed events (INFRA-3570's slice builds it),
so the rig appends each card as a controller.feed event row in the form INFRA-9487's spec and
model/testdata/event_payloads/controller.feed-writer*.json give, and Dispatch's outbox forwards it to
role legion-ctl-controller (outbox/publisher.go eventDestinations).

Answer: INFRA-9487 R2 (spec v20, approved) says every message an agent sends the controller reaches it,
and its ask f85c2643 was answered "DELETE THE CONTROLLER MESSAGE BLOCKS"; pi-envoy's
src/controller-inbound.ts delivers every message. So the run sends the 'One board request' input
(B-BOARD, an agent's request on the role topic) and expects it in the session.
"""
import argparse
import http.server
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid

ap = argparse.ArgumentParser()
ap.add_argument("--run-dir", required=True)
ap.add_argument("--bin", required=True)
ap.add_argument("--pi-envoy", required=True, help="the pi-envoy extension file (dist/envoy.js)")
ap.add_argument("--pi-legion", required=True, help="the pi-legion extension file (dist/legion.js)")
ap.add_argument("--natsjs", required=True)
ap.add_argument("--pg", required=True, help="postgres://user@127.0.0.1:port")
ap.add_argument("--worktree", required=True)
ap.add_argument("--omp", default="/opt/omp/bin/omp")
ap.add_argument("--settle", type=int, default=240)
ap.add_argument("--hold", type=int, default=40)
args = ap.parse_args()

RUN = os.path.abspath(args.run_dir)
os.makedirs(f"{RUN}/logs", exist_ok=True)
BUN = shutil.which("bun")
PATH = f"{os.path.dirname(BUN)}:/usr/local/bin:/usr/bin:/bin"
PROJECT = "CTL"
PROJECT_TOKEN = "ctl"
ROLE = "legion-ctl-controller"
ROLE_TOPIC = f"notifications.role.{ROLE}"
NOTICE_SUBJECT = f"notifications.legion.{PROJECT_TOKEN}.controller"
PERSON = "ctl-person"
PEER = "peer-agent-ctlin"
AUDIENCE = "envoy-listener-e2e"
PRINCIPAL = "system:serviceaccount:e2e:dispatch"
START_MESSAGE = ("Legion controller start: read your open records and the live state, as step 1 of "
                 "your role's Workflow says. Then end the turn.")
MARK = "CI" + uuid.uuid4().hex[:8].upper()
procs = {}
notes = []


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def note(text):
    line = f"[{now()}] {text}"
    print(line, flush=True)
    notes.append(line)
    with open(f"{RUN}/notes.log", "a") as f:
        f.write(line + "\n")


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def start(label, argv, env, stdin=None):
    log = open(f"{RUN}/logs/{label}.log", "ab")
    p = subprocess.Popen(argv, env=env, stdout=log, stderr=subprocess.STDOUT if stdin is None else log,
                         stdin=stdin, start_new_session=True, cwd=RUN)
    procs[label] = p
    with open(f"{RUN}/pids.txt", "a") as f:
        f.write(f"{label} {p.pid}\n")
    note(f"started {label} pid {p.pid}")
    return p


def wait_for(what, probe, limit, label=None):
    deadline = time.time() + limit
    while time.time() < deadline:
        if label is not None and procs[label].poll() is not None:
            raise SystemExit(f"{label} exited {procs[label].returncode} while waiting for {what}")
        try:
            value = probe()
        except Exception:
            value = None
        if value:
            return value
        time.sleep(0.5)
    raise SystemExit(f"timed out after {limit}s waiting for {what}")


def log_match(label, pattern):
    with open(f"{RUN}/logs/{label}.log", errors="replace") as f:
        m = re.search(pattern, f.read())
    return m.group(1) if m else None


def call(method, url, body=None, headers=None, timeout=20):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json", **(headers or {})})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read().decode()
            return r.status, (json.loads(raw) if raw.strip() else None)
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, raw


def stop_all():
    omp = procs.pop("omp", None)
    if omp is not None and omp.poll() is None:
        try:
            omp.stdin.close()
        except Exception:
            pass
        try:
            omp.wait(20)
            note(f"omp exited {omp.returncode} on its stdin's end of file")
        except subprocess.TimeoutExpired:
            os.killpg(omp.pid, signal.SIGKILL)
            omp.wait()
            note("omp did not exit on end of file within 20 s; killed its process group")
    for label in reversed(list(procs)):
        p = procs[label]
        if p.poll() is None:
            os.killpg(p.pid, signal.SIGTERM)
            try:
                p.wait(10)
            except subprocess.TimeoutExpired:
                os.killpg(p.pid, signal.SIGKILL)
                p.wait()
        note(f"stopped {label} (pid {p.pid}, exit {p.returncode})")


# ---------------------------------------------------------------- stand-in daemon and model
model_requests = []
daemon_requests = []
lock = threading.Lock()
PLUGIN_CONTRACT = json.load(open(os.path.join(os.path.dirname(os.path.dirname(args.pi_legion)), "package.json")))["legion"]["daemonApiVersion"]


def sse(text, mid):
    events = [
        ("message_start", {"type": "message_start", "message": {"id": mid, "type": "message", "role": "assistant", "model": "standin-model", "content": [], "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 5, "output_tokens": 1}}}),
        ("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}),
        ("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": text}}),
        ("content_block_stop", {"type": "content_block_stop", "index": 0}),
        ("message_delta", {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": None}, "usage": {"output_tokens": 1}}),
        ("message_stop", {"type": "message_stop"}),
    ]
    return "".join(f"event: {n}\ndata: {json.dumps(d)}\n\n" for n, d in events).encode()


class Standin(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def _body(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        try:
            return json.loads(raw) if raw else None
        except Exception:
            return {"_raw": raw.decode(errors="replace")}

    def _send(self, status, obj=None, headers=None, raw=None, ctype="application/json"):
        payload = raw if raw is not None else (b"" if obj is None else json.dumps(obj).encode())
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(payload)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(payload)

    def handle_any(self):
        body = self._body()
        path = self.path.split("?")[0]
        at = time.time()
        if path.startswith("/anthropic/"):
            if path.endswith("/v1/messages") and self.command == "POST":
                with lock:
                    index = len(model_requests)
                    model_requests.append({"index": index, "at": at, "path": path, "body": body})
                    with open(f"{RUN}/model-requests.jsonl", "a") as f:
                        f.write(json.dumps({"index": index, "at": at, "path": path, "body": body}) + "\n")
                self._send(200, raw=sse("Noted.", f"msg_{index}"), ctype="text/event-stream")
                return
            self._send(200, {"data": []})
            return
        with lock:
            daemon_requests.append({"at": at, "method": self.command, "path": path, "body": body})
            with open(f"{RUN}/daemon-requests.jsonl", "a") as f:
                f.write(json.dumps({"at": at, "method": self.command, "path": path, "body_keys": sorted(body) if isinstance(body, dict) else None}) + "\n")
        if path == "/healthz":
            self._send(200, {"status": "ok", "project": PROJECT}, {"Legion-Daemon-Contract": str(PLUGIN_CONTRACT)})
        elif path == "/legion/v1/state":
            state = json.load(open(f"{args.worktree}/packages/contracts/fixtures/daemon-api/state-controller-claim.json"))
            state["daemon"]["project"] = PROJECT
            self._send(200, state)
        elif path == "/legion/v1/claims/register":
            self._send(200, {"claimToken": ROLE, "role": "controller", "generation": 2, "secret": "Q29udHJvbGxlZEJ5TGVnaW9u"})
        elif path == "/legion/v1/claims/ready":
            self._send(204)
        elif path == "/legion/v1/grants":
            self._send(200, {"grantId": f"ctlin-grant-{len(daemon_requests)}", "expiresAt": "2099-01-01T00:00:00Z"})
        else:
            self._send(404, {"error": f"no stand-in route {path}"})

    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = handle_any


standin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Standin)
threading.Thread(target=standin.serve_forever, daemon=True).start()
STANDIN = f"http://127.0.0.1:{standin.server_address[1]}"

readings = {"marker": MARK}
try:
    note(f"run marker {MARK}; plugin pi-envoy {args.pi_envoy}; pi-legion {args.pi_legion}; daemon contract {PLUGIN_CONTRACT}")
    # ------------------------------------------------------------ NATS
    start("natsd", [f"{args.bin}/natsd", "-p", "-1", "-m", "-1", "-js", "-store_dir", f"{RUN}/nats-store"],
          {"PATH": PATH, "HOME": f"{RUN}/nats-home"})
    nats_addr = wait_for("natsd's client address", lambda: log_match("natsd", r"Listening for client connections on (\S+:\d+)"), 30, "natsd")
    mon_addr = wait_for("natsd's monitor address", lambda: log_match("natsd", r"Starting http monitor on (\S+:\d+)"), 30, "natsd")
    NATS = f"nats://{nats_addr}"
    MON = f"http://{mon_addr}"
    wait_for("natsd healthy", lambda: call("GET", f"{MON}/healthz")[1].get("status") == "ok", 30, "natsd")
    out = subprocess.run([f"{args.bin}/fixturebuckets", "-url", NATS], capture_output=True, text=True, env={"PATH": PATH, "HOME": f"{RUN}/nats-home"})
    open(f"{RUN}/logs/fixturebuckets.log", "w").write(out.stdout + out.stderr)
    if out.returncode != 0:
        raise SystemExit(f"fixturebuckets failed: {out.stderr[-500:]}")
    note(f"natsd at {NATS}, monitor {MON}; fixturebuckets provisioned")

    def natstool(*a):
        r = subprocess.run([BUN, f"{args.natsjs}/natstool.mjs", *a], capture_output=True, text=True,
                           env={"PATH": PATH, "HOME": f"{RUN}/bun-home",
                                "NATS_TRANSPORT_MODULE": os.environ["NATS_TRANSPORT_MODULE"],
                                "NATS_JETSTREAM_MODULE": os.environ["NATS_JETSTREAM_MODULE"]},
                           cwd=args.natsjs, timeout=120)
        if r.returncode != 0:
            raise RuntimeError(f"natstool {a[0]} failed: {r.stderr[-800:]}")
        return r.stdout

    # ------------------------------------------------------------ identity issuer, listeners
    token_file = f"{RUN}/dispatch-identity-token"
    start("dev-oidc-issuer", [f"{args.bin}/dev-oidc-issuer", "--token", f"{AUDIENCE}={PRINCIPAL}={token_file}"], {"PATH": PATH, "HOME": f"{RUN}/issuer-home"})
    issuer = wait_for("issuer url", lambda: log_match("dev-oidc-issuer", r"issuer listening url=(\S+)"), 60, "dev-oidc-issuer")
    wait_for("Dispatch's identity token", lambda: os.path.exists(token_file) and os.path.getsize(token_file) > 0, 30, "dev-oidc-issuer")
    listener_token = uuid.uuid4().hex + uuid.uuid4().hex
    lport = {}
    for name in ("shared", "dispatch"):
        lport[name] = free_port()
        env = {"PATH": PATH, "HOME": f"{RUN}/listener-{name}-home", "PORT": str(lport[name]), "ENVOY_LISTEN_HOST": "127.0.0.1",
               "ENVOY_MACHINE_ID": name, "NATS_URLS": NATS, "ENVOY_CONSUMER_NAMES": "fixed"}
        if name == "dispatch":
            env.update({"ENVOY_API_TOKEN": listener_token, "ENVOY_OIDC_ISSUER": issuer, "ENVOY_OIDC_AUDIENCE": AUDIENCE, "ENVOY_DISPATCH_PRINCIPAL": PRINCIPAL})
        start(f"listener-{name}", [f"{args.bin}/listener"], env)
        wait_for(f"listener {name} healthy", lambda: call("GET", f"http://127.0.0.1:{lport[name]}/healthz")[1].get("status") == "healthy", 90, f"listener-{name}")
        note(f"listener {name} healthy on 127.0.0.1:{lport[name]}")
    SHARED = f"http://127.0.0.1:{lport['shared']}"

    # ------------------------------------------------------------ Dispatch
    database = "ctlin_" + uuid.uuid4().hex[:8]
    subprocess.run(["psql", f"{args.pg}/postgres?sslmode=disable", "-Atqc", f'create database "{database}"'], check=True)
    DB = f"{args.pg}/{database}?sslmode=disable"
    readings["database"] = database
    agent_token = uuid.uuid4().hex + uuid.uuid4().hex
    dport = free_port()
    DISPATCH = f"http://127.0.0.1:{dport}"
    os.makedirs(f"{RUN}/web-dist", exist_ok=True)
    start("dispatch", [f"{args.bin}/dispatch"], {
        "PATH": PATH, "HOME": "/nonexistent", "XDG_CONFIG_HOME": "/nonexistent", "XDG_DATA_HOME": "/nonexistent",
        "DATABASE_URL": DB, "DISPATCH_AGENT_TOKEN": agent_token, "DISPATCH_IDENTITY": "header:X-Dispatch-User",
        "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(dport),
        "DISPATCH_SERVER_URL": DISPATCH, "DISPATCH_SIGNING_KEY": uuid.uuid4().hex + uuid.uuid4().hex, "DISPATCH_WEB_DIST": f"{RUN}/web-dist",
        "ENVOY_URL": f"http://127.0.0.1:{lport['dispatch']}", "NATS_URLS": NATS, "ENVOY_ACCOUNT_TOKEN_FILE": token_file})
    wait_for("Dispatch healthy with NATS", lambda: (lambda b: b.get("ok") and b.get("nats"))(call("GET", f"{DISPATCH}/healthz")[1]), 240, "dispatch")
    note(f"Dispatch healthy at {DISPATCH}, database {database}")

    def as_person(method, path, body=None):
        return call(method, f"{DISPATCH}{path}", body, {"X-Dispatch-User": PERSON})

    def as_agent(method, path, body, session):
        return call(method, f"{DISPATCH}{path}", {**body, "actor": {"kind": "session", "id": session}}, {"Authorization": f"Bearer {agent_token}"})

    def ok(answer, what):
        status, body = answer
        if not 200 <= status < 300:
            raise SystemExit(f"Dispatch refused {what}: {status} {json.dumps(body)[:600]}")
        return body

    ok(as_person("POST", "/api/v1/projects", {"key": PROJECT, "name": "Controller inbound check"}), "the project")
    issue_comments = ok(as_person("POST", "/api/v1/issues", {"project": PROJECT, "title": "Board questions for the controller", "force": True}), "issue 1")["key"]
    issue_agent = ok(as_person("POST", "/api/v1/issues", {"project": PROJECT, "title": "An agent's working issue", "force": True}), "issue 2")["key"]
    issue_close = ok(as_person("POST", "/api/v1/issues", {"project": PROJECT, "title": f"{MARK} F-CLOSED source issue", "force": True}), "the issue to close")["key"]
    issue_prio = ok(as_person("POST", "/api/v1/issues", {"project": PROJECT, "title": f"{MARK} F-PRIORITY source issue", "priority": 2, "force": True}), "the issue to re-prioritise")["key"]
    note(f"issues: {issue_comments} (person comments), {issue_agent} (agent comment), {issue_close} (closed), {issue_prio} (priority)")

    # ------------------------------------------------------------ the controller session
    home = f"{RUN}/controller/home"
    for d in (f"{home}/.config/legion", f"{home}/.omp", f"{RUN}/controller/cwd", f"{RUN}/controller/sessions", f"{RUN}/controller/tmp", f"{RUN}/controller/state"):
        os.makedirs(d, exist_ok=True)
    json.dump({"envoy": {"url": SHARED, "natsUrls": [NATS]}, "dispatch": {"enabled": True, "serverUrl": DISPATCH, "token": agent_token}},
              open(f"{home}/.config/legion/envoy.json", "w"))
    os.chmod(f"{home}/.config/legion/envoy.json", 0o600)
    boot = f"{RUN}/controller/LEGION_BOOT_TOKEN"
    open(boot, "w").write(uuid.uuid4().hex + "\n")
    os.chmod(boot, 0o600)
    roles = f"{args.worktree}/packages/daemon/internal/prompts/roles"
    prompt_file = f"{RUN}/controller/system-prompt.md"
    with open(prompt_file, "w") as f:
        for part in ("controller.md", "common.md", "controller-headless.md"):
            f.write(open(f"{roles}/{part}").read().rstrip() + "\n\n")
    omp_env = {
        "PATH": PATH, "HOME": home, "TMPDIR": f"{RUN}/controller/tmp", "OMP_SESSION_STORAGE": "file",
        "ANTHROPIC_BASE_URL": f"{STANDIN}/anthropic", "ANTHROPIC_API_KEY": "standin-key",
        "LEGION_CONTROLLER": "1", "LEGION_ROLE_PROFILE": "rebuilt", "LEGION_ROLE": "controller",
        "LEGION_BOOT_TOKEN_FILE": boot, "LEGION_DAEMON_URL": STANDIN, "LEGION_PROJECT": PROJECT_TOKEN,
        "LEGION_STATE_DIR": f"{RUN}/controller/state", "ENVOY_URL": SHARED, "ENVOY_NATS_URL": NATS,
        "DISPATCH_URL": DISPATCH, "DISPATCH_TOKEN": agent_token, "ENVOY_HEARTBEAT_MS": "10000",
        "TOKIO_WORKER_THREADS": "4", "RAYON_NUM_THREADS": "4", "UV_THREADPOOL_SIZE": "4",
    }
    omp_argv = [args.omp, "--mode", "rpc", "--no-ui", "--model", "anthropic/claude-haiku-4-5", "--thinking", "off",
                "--cwd", f"{RUN}/controller/cwd", "--session-dir", f"{RUN}/controller/sessions",
                "--no-extensions", "--no-rules", "--no-lsp", "--no-title", "--no-skills",
                "--append-system-prompt", prompt_file, "-e", args.pi_envoy, "-e", args.pi_legion]
    open(f"{RUN}/controller/argv.json", "w").write(json.dumps({"argv": omp_argv, "env_names": sorted(omp_env)}, indent=1))
    rpc_log = open(f"{RUN}/logs/omp-rpc.jsonl", "ab")
    errlog = open(f"{RUN}/logs/omp-stderr.log", "ab")
    omp = subprocess.Popen(omp_argv, env=omp_env, stdin=subprocess.PIPE, stdout=rpc_log, stderr=errlog, start_new_session=True, cwd=f"{RUN}/controller/cwd")
    procs["omp"] = omp
    with open(f"{RUN}/pids.txt", "a") as f:
        f.write(f"omp {omp.pid}\n")
    note(f"started omp pid {omp.pid}")

    def rpc(command):
        cid = uuid.uuid4().hex
        omp.stdin.write((json.dumps({**command, "id": cid}) + "\n").encode())
        omp.stdin.flush()

        def answer():
            with open(f"{RUN}/logs/omp-rpc.jsonl", errors="replace") as f:
                for line in f:
                    try:
                        frame = json.loads(line)
                    except Exception:
                        continue
                    if frame.get("type") == "response" and frame.get("id") == cid:
                        return frame
            return None
        return wait_for(f"omp's answer to {command['type']}", answer, 120, "omp")

    state = rpc({"type": "get_state"})
    sid = state["data"]["sessionId"]
    session_file = state["data"].get("sessionFile")
    readings["session"] = {"id": sid, "file": session_file}
    note(f"controller session {sid}, transcript {session_file}")
    holder = wait_for("the controller role's claim", lambda: (lambda b: b.get("holder") == sid and b)(call("GET", f"{SHARED}/v1/roles/{ROLE}")[1]), 120, "omp")
    note(f"listener shared: role {ROLE} held by {holder.get('holder')}")
    registry = call("GET", f"{SHARED}/v1/registry/{sid}")
    readings["registry"] = registry[1]
    note(f"registry entry: {json.dumps(registry[1])[:600]}")
    wait_for("the controller's ready call", lambda: any(r["path"] == "/legion/v1/claims/ready" for r in daemon_requests), 60, "omp")
    before_start = len(model_requests)
    omp.stdin.write((json.dumps({"type": "prompt", "id": uuid.uuid4().hex, "message": START_MESSAGE}) + "\n").encode())
    omp.stdin.flush()
    wait_for("the start turn's model request", lambda: len(model_requests) > before_start, 120, "omp")

    def idle():
        s = rpc({"type": "get_state"})["data"]
        return (not s.get("isStreaming")) and s.get("isSettled", True)
    wait_for("the start turn to settle", idle, 120, "omp")
    note(f"start turn settled; {len(model_requests)} model requests so far")
    readings["requests_before_inputs"] = len(model_requests)

    # ------------------------------------------------------------ inputs
    inputs = []

    def record(label, kind, expected, how, answer, text):
        inputs.append({"label": label, "token": f"{MARK} {label}", "kind": kind, "expected_in_session": expected, "how": how,
                       "answer_status": answer[0] if answer else None, "answer": json.dumps(answer[1])[:1500] if answer else None,
                       "text": text, "at": now()})
        note(f"sent {label}: {how} -> {answer[0] if answer else 'n/a'}")

    def last_event(issue, etype):
        q = f"select id from events where issue_key = '{issue}' and type = '{etype}' order by id desc limit 1"
        return int(subprocess.run(["psql", DB, "-Atqc", q], capture_output=True, text=True, check=True).stdout.strip())

    def insert_feed(write_type, write_id, changes, text):
        payload = {"project": PROJECT, "write": {"event_type": write_type, "event_id": write_id, "actor": {"kind": "user", "id": PERSON}},
                   "changes": changes, "text": text}
        sql = ("begin;\n"
               "with appended as (insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, published_at) "
               f"values (null, null, '{PROJECT}', coalesce((select last_seq from projects where key = '{PROJECT}') + 1, 0), 'controller.feed', "
               "'{\"kind\":\"system\",\"id\":\"controller-feed\"}'::jsonb, $feed$" + json.dumps(payload) + "$feed$::jsonb, true, null) "
               "returning id, seq), project as (update projects set last_seq = appended.seq from appended where projects.key = '"
               + PROJECT + "') select id, seq from appended;\ncommit;")
        r = subprocess.run(["psql", DB, "-Atq", "-v", "ON_ERROR_STOP=1", "-c", sql], capture_output=True, text=True)
        return (0 if r.returncode == 0 else 1), (r.stdout + r.stderr).strip(), payload

    # feed card 1: a new issue
    created = ok(as_person("POST", "/api/v1/issues", {"project": PROJECT, "title": f"{MARK} F-NEW new issue in CTL", "priority": 3, "force": True}), "the new issue")
    new_key = created["key"]
    text = f"Created {new_key}: {MARK} F-NEW new issue in CTL\n{MARK} F-NEW-DETAIL priority P3, status todo"
    rc, out, payload = insert_feed("issue.created", last_event(new_key, "issue.created"), [{"kind": "created", "issue": new_key, "title": f"{MARK} F-NEW new issue in CTL"}], text)
    record("F-NEW", "feed", True, f"controller.feed event row (write issue.created on {new_key}) appended to Dispatch's events; the outbox routes it to role {ROLE}", (200 if rc == 0 else 500, {"psql": out, "payload": payload}), text)
    time.sleep(3)
    # feed card 2: an issue closed
    ok(as_person("PATCH", f"/api/v1/issues/{issue_close}", {"status": "done"}), "the close")
    text = f"Closed {issue_close}: {MARK} F-CLOSED source issue\n{MARK} F-CLOSED-DETAIL closed as done by {PERSON}"
    rc, out, payload = insert_feed("issue.closed", last_event(issue_close, "issue.closed"), [{"kind": "closed", "issue": issue_close, "title": f"{MARK} F-CLOSED source issue"}], text)
    record("F-CLOSED", "feed", True, f"controller.feed event row (write issue.closed on {issue_close}) appended to Dispatch's events", (200 if rc == 0 else 500, {"psql": out, "payload": payload}), text)
    time.sleep(3)
    # feed card 3: a priority change
    ok(as_person("PATCH", f"/api/v1/issues/{issue_prio}", {"priority": 1}), "the priority change")
    text = f"Priority of {issue_prio} ({MARK} F-PRIORITY source issue) changed from P2 to P1\n{MARK} F-PRIORITY-DETAIL changed by {PERSON}"
    rc, out, payload = insert_feed("issue.updated", last_event(issue_prio, "issue.updated"), [{"kind": "level", "issue": issue_prio, "field": "priority", "before": "P2", "after": "P1"}], text)
    record("F-PRIORITY", "feed", True, f"controller.feed event row (write issue.updated on {issue_prio}, priority) appended to Dispatch's events", (200 if rc == 0 else 500, {"psql": out, "payload": payload}), text)
    time.sleep(3)

    # a person's deliberate messages, one per route
    text = f"{MARK} P-ROLE: please rank {issue_comments} above the backlog."
    record("P-ROLE", "person", True, f"person {PERSON} comment on {issue_comments} mentioning role:{ROLE}",
           as_person("POST", f"/api/v1/issues/{issue_comments}/comments", {"body": text, "mentions": [{"target": f"role:{ROLE}"}]}), text)
    time.sleep(3)
    text = f"{MARK} P-SESSION: please triage {issue_comments}."
    record("P-SESSION", "person", True, f"person {PERSON} comment on {issue_comments} mentioning session:{sid}",
           as_person("POST", f"/api/v1/issues/{issue_comments}/comments", {"body": text, "mentions": [{"target": f"session:{sid}"}]}), text)
    time.sleep(3)
    root_text = f"{MARK} THREAD-ROOT: the controller asks whether {issue_comments} should move to the backlog."
    root = as_agent("POST", f"/api/v1/issues/{issue_comments}/comments", {"body": root_text}, sid)
    root_id = ok(root, "the controller's thread root")["id"]
    record("THREAD-ROOT", "controller's own", None, f"comment on {issue_comments} by session {sid} (agent token, actor session), the thread the person replies in", root, root_text)
    time.sleep(3)
    text = f"{MARK} P-REPLY: yes, move it to the backlog."
    record("P-REPLY", "person", True, f"person {PERSON} reply (reply_to {root_id}) in the thread session {sid} started",
           as_person("POST", f"/api/v1/issues/{issue_comments}/comments", {"body": text, "reply_to": root_id}), text)
    time.sleep(3)
    text = f"{MARK} P-DIRECT: please look at the board."
    record("P-DIRECT", "person", True, f"person {PERSON} direct message POST /api/v1/agents/{sid}/messages (delivery steer)",
           as_person("POST", f"/api/v1/agents/{sid}/messages", {"body": text, "delivery": "steer"}), text)
    time.sleep(3)
    # an agent's comment that names no controller
    text = f"{MARK} A-UNADDRESSED: pushed the fix for the flaky test."
    record("A-UNADDRESSED", "agent", False, f"comment on {issue_agent} by session {PEER} (agent token), no mention",
           as_agent("POST", f"/api/v1/issues/{issue_agent}/comments", {"body": text}, PEER), text)
    time.sleep(3)
    # a GitHub event on a topic the controller did not subscribe to
    gid = str(uuid.uuid4())
    gtopic = "notifications.github.acme.widgets.pull_request.opened"
    text = f"{MARK} G-GITHUB pull request acme/widgets#7 opened"
    envelope = {"event_id": gid, "source": "github", "source_event_id": f"github-{gid}", "topic": gtopic, "dedupe_key": f"github.{gid}",
                "issued_at": int(time.time() * 1000), "payload_summary": text,
                "payload": json.dumps({"action": "opened", "repository": {"full_name": "acme/widgets"}, "number": 7, "title": text}), "trace_id": gid}
    out = natstool("publish", NATS, gtopic, json.dumps(envelope))
    record("G-GITHUB", "github", False, f"core NATS publish of a source-github envelope on {gtopic}", (200, out.strip()), text)
    time.sleep(3)
    # under 'One board request': an agent's board request on the controller's role topic
    text = f"Board request from {PEER}: please file a new issue in {PROJECT} for the flaky deploy check. {MARK} B-BOARD"
    record("B-BOARD", "agent board request", True, f"listener shared POST /v1/messages/publish topic {ROLE_TOPIC}, source agent, source_session {PEER}",
           call("POST", f"{SHARED}/v1/messages/publish", {"topic": ROLE_TOPIC, "source": "agent", "source_session": PEER, "message": text}), text)
    readings["inputs"] = inputs
    readings["inputs_done_at"] = now()

    # ------------------------------------------------------------ settle
    def session_text():
        out = []
        sdir = f"{RUN}/controller/sessions"
        for root_dir, _, files in os.walk(sdir):
            for name in sorted(files):
                if name.endswith(".jsonl"):
                    out.append(open(os.path.join(root_dir, name), errors="replace").read())
        return "\n".join(out)
    expected = [i["token"] for i in inputs if i["expected_in_session"]]
    t0 = time.time()
    while time.time() - t0 < args.settle:
        text_now = session_text()
        if all(tok in text_now for tok in expected):
            break
        time.sleep(2)
    note(f"after {int(time.time() - t0)} s: {sum(t in session_text() for t in expected)}/{len(expected)} expected inputs in the transcript; holding {args.hold} s more")
    time.sleep(args.hold)
    wait_for("the session to settle", idle, 180, "omp")
    readings["settled_at"] = now()
    readings["model_requests_total"] = len(model_requests)

    # ------------------------------------------------------------ readings before the planted wake
    def dump_stream(path):
        out = natstool("dump", NATS, "ENVOY_NOTIFICATIONS")
        open(path, "w").write(out)
        return [json.loads(l) for l in out.splitlines() if l.strip()]
    stream = dump_stream(f"{RUN}/stream.jsonl")
    open(f"{RUN}/consumers.jsonl", "w").write(natstool("consumers", NATS, "ENVOY_NOTIFICATIONS"))
    readings["stream_count"] = len(stream)
    readings["notice_subject_messages"] = [m for m in stream if m.get("subject", "").startswith(f"notifications.legion.{PROJECT_TOKEN}.")]
    q = ("select coalesce(json_agg(t order by id), '[]') from (select id, type, issue_key, project_key, actor, notify, published_at, "
         f"published_destinations, payload from events where payload::text like '%{MARK}%' or type = 'controller.feed') t")
    readings["dispatch_events"] = json.loads(subprocess.run(["psql", DB, "-Atqc", q], capture_output=True, text=True, check=True).stdout)
    tables = subprocess.run(["psql", DB, "-Atqc", "select table_name from information_schema.tables where table_schema='public' and table_name like '%deliver%' order by 1"], capture_output=True, text=True).stdout.split()
    readings["delivery_tables"] = {}
    for t in tables:
        r = subprocess.run(["psql", DB, "-Atqc", f"select coalesce(json_agg(x), '[]') from {t} x"], capture_output=True, text=True)
        if r.returncode == 0:
            try:
                readings["delivery_tables"][t] = json.loads(r.stdout)
            except Exception:
                readings["delivery_tables"][t] = r.stdout[:2000]
    shutil.copytree(f"{RUN}/controller/sessions", f"{RUN}/transcripts", dirs_exist_ok=True)
    readings["daemon_requests"] = [{k: v for k, v in d.items() if k != "body"} for d in daemon_requests]

    # ------------------------------------------------------------ instrument control: a planted wake
    wid = str(uuid.uuid4())
    wake_text = f"triage on {PROJECT}-{MARK} PLANTED-WAKE"
    wake = {"event_id": wid, "source": "agent", "source_event_id": wid, "topic": NOTICE_SUBJECT, "dedupe_key": f"legion-outbox:{wid}",
            "issued_at": int(time.time() * 1000), "payload": json.dumps({"kind": "triage"}), "payload_summary": wake_text, "trace_id": wid}
    natstool("publish", NATS, NOTICE_SUBJECT, json.dumps(wake))
    note(f"instrument control: planted a wake on {NOTICE_SUBJECT} after the readings ({wake_text})")
    try:
        wait_for("the planted wake in the transcript", lambda: "PLANTED-WAKE" in session_text(), 90, "omp")
        planted_in_session = True
    except SystemExit:
        planted_in_session = False
    stream_after = dump_stream(f"{RUN}/stream-after-plant.jsonl")
    readings["planted_wake"] = {"subject": NOTICE_SUBJECT, "in_stream": any("PLANTED-WAKE" in m.get("data", "") for m in stream_after),
                                "in_session": planted_in_session}
    time.sleep(5)
    shutil.copytree(f"{RUN}/controller/sessions", f"{RUN}/transcripts-after-plant", dirs_exist_ok=True)
    readings["model_requests_after_plant"] = len(model_requests)
finally:
    readings["notes"] = notes
    json.dump(readings, open(f"{RUN}/readings.json", "w"), indent=1)
    stop_all()
    standin.shutdown()
    try:
        db = readings.get("database")
        if db:
            subprocess.run(["psql", f"{args.pg}/postgres?sslmode=disable", "-Atqc", f'drop database "{db}" with (force)'], check=False)
            note(f"dropped database {db}")
    except Exception as e:
        note(f"could not drop the database: {e}")
    json.dump(readings, open(f"{RUN}/readings.json", "w"), indent=1)
