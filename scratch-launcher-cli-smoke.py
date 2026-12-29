#!/usr/bin/env python3
"""Throwaway smoke of a built `legion launcher`: a session's source list must outlive its pod.

LEGION_SMOKE_BINARY names the built binary and LEGION_TEST_PG_DSN an isolated test server.
The driver makes a database of its own on that server and drops it at the end.
It never reads the OMP_SESSION_SQL_DSN_FILE that it inherits.

Standard output holds one JSON object per line, and the last one is the verdict.
Exit 0 is a pass, 1 a failed check or cleanup, 2 a missing prerequisite.
"""

import contextlib
import hashlib
import json
import os
import re
import secrets
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import traceback
import uuid
from pathlib import Path
from urllib.parse import parse_qsl, quote, unquote, urlencode, urlsplit

STEP_SECONDS = 45
RUN_SECONDS = 300
DROP_RETRY_SECONDS = 10
STOP_GRACE_MS = 15_000
MAX_FRAME_BYTES = 1 << 20
MAX_SOCKET_PATH_BYTES = 107
SANDBOX, ROLE, POD_UID = "launcher-cli-smoke", "tester", "launcher-cli-smoke-pod"

ENTRIES_LEFT_BY_CUT = {"cut to the first entry": 1, "cut to nothing": 0}

CHILD = r"""
set -eu
umask 077
exec 3>"$SMOKE_CONTROL/done" 4<"$SMOKE_CONTROL/steps"
if [ -e "$SMOKE_TRANSCRIPT" ]; then cp "$SMOKE_TRANSCRIPT" "$SMOKE_CONTROL/transcript"; fi
if [ -e "$SMOKE_SOURCES" ]; then cp "$SMOKE_SOURCES" "$SMOKE_CONTROL/sources"; fi
printf '%s' "$LEGION_CLAUDE_SAVE_SOCKET" >"$SMOKE_CONTROL/socket"
echo ready >&3
while read -r verb name; do
  mkdir -p "$(dirname "$SMOKE_TRANSCRIPT")"
  case $verb in
  add) cat "$SMOKE_GIVEN/$name.sources" >>"$SMOKE_SOURCES" ;;
  cut) cat "$SMOKE_GIVEN/$name.sources" >"$SMOKE_SOURCES" ;;
  *) exit 64 ;;
  esac
  cat "$SMOKE_GIVEN/$name.words" >>"$SMOKE_TRANSCRIPT"
  echo "$verb $name" >&3
done <&4
"""

ROWS = """
SELECT coalesce(jsonb_agg(jsonb_build_object(
  'path', f.path, 'byte_len', f.byte_len, 'mtime_ms', f.mtime_ms,
  'pieces', jsonb_build_array(jsonb_build_object(
      'start', 0, 'hex', encode(convert_to(f.content, 'UTF8'), 'hex'))) || coalesce((
    SELECT jsonb_agg(jsonb_build_object(
      'start', p.start_offset, 'hex', encode(convert_to(p.content, 'UTF8'), 'hex')) ORDER BY p.start_offset)
    FROM public.omp_session_files_parts p WHERE p.path = f.path), '[]'::jsonb)
) ORDER BY f.path), '[]'::jsonb)
FROM public.omp_session_files f WHERE strpos(f.path, :'session') > 0;
"""


class Unusable(Exception):
    pass


class Failed(Exception):
    pass


def shown(value):
    if isinstance(value, bytes):
        return value.decode("utf-8", "backslashreplace")
    if isinstance(value, dict):
        return {key: shown(member) for key, member in value.items()}
    return value


def json_line(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode() + b"\n"


def unfenced(content):
    return re.sub(rb"(?m)^\n", b"", content)


def read_if_there(path):
    return path.read_bytes() if path.exists() else None


def session_members(leader):
    members = []
    for stat in Path("/proc").glob("[0-9]*/stat"):
        try:
            fields = stat.read_bytes().rpartition(b") ")[2].split()
        except OSError:
            continue
        if len(fields) > 3 and int(fields[3]) == leader and fields[0] != b"Z":
            members.append(int(stat.parent.name))
    return members


class Evidence:
    def __init__(self):
        self.hidden = {}
        self.checks = 0

    def hide(self, text, label):
        self.hidden[json.dumps(text, ensure_ascii=False)[1:-1]] = label

    def emit(self, event, **fields):
        line = json.dumps({"event": event, **fields}, ensure_ascii=False)
        for text, label in self.hidden.items():
            line = line.replace(text, label)
        print(line, flush=True)

    def check(self, name, got, want):
        passed = got == want
        detail = {} if passed else {"got": shown(got), "want": shown(want)}
        self.emit("check", name=name, passed=passed, **detail)
        if not passed:
            raise Failed(name)
        self.checks += 1


class Deadline:
    def __init__(self):
        self.end = time.monotonic() + RUN_SECONDS

    def bound(self, what):
        left = self.end - time.monotonic()
        if left <= 0:
            raise Failed(f"the {RUN_SECONDS} s of the run ended before {what}")
        return min(STEP_SECONDS, left)


class Database:
    def __init__(self, evidence, deadline, server):
        try:
            parts = urlsplit(server)
            query = parse_qsl(parts.query, keep_blank_values=True)
        except ValueError:
            raise Unusable("LEGION_TEST_PG_DSN is no URL that can be read") from None
        if parts.scheme not in ("postgres", "postgresql"):
            raise Unusable("LEGION_TEST_PG_DSN must be a postgres:// URL")
        if any(key == "password" for key, _ in query):
            raise Unusable("LEGION_TEST_PG_DSN must hold its password before the host, not in its query")
        self.evidence, self.deadline = evidence, deadline
        self.name = f"legion_launcher_cli_smoke_{secrets.token_hex(8)}"
        userinfo, at, address = parts.netloc.rpartition("@")
        user, _, password = userinfo.partition(":")
        self.password = unquote(password)
        settings = urlencode([pair for pair in query if not pair[0].startswith("pool_")], quote_via=quote)

        def url(login, database):
            suffix = f"?{settings}" if settings else ""
            return f"{parts.scheme}://{login}{at}{address}/{quote(database, safe='')}{suffix}"

        self.admin = url(user, unquote(parts.path[1:]))
        self.own = url(user, self.name)
        self.launcher_url = url(userinfo, self.name)
        evidence.hide(server, "<test server URL>")
        evidence.hide(self.launcher_url, "<smoke database URL>")
        if password:
            evidence.hide(f":{password}@", ":<hidden>@")

    def sql(self, url, text, seconds, **names):
        command = ["psql", "-X", "-w", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-d", url]
        for name, value in names.items():
            command += ["-v", f"{name}={value}"]
        env = {"PATH": os.environ["PATH"], "LC_ALL": "C.UTF-8", "PGCLIENTENCODING": "UTF8", "PGPASSWORD": self.password}
        run = subprocess.run(command, input=text, env=env, capture_output=True, encoding="utf-8", timeout=seconds)
        if run.returncode != 0:
            raise Failed(f"psql exited {run.returncode}: {run.stderr.strip()}")
        return run.stdout.strip()

    def create(self):
        version = self.sql(
            self.admin,
            f"create database {self.name} strategy file_copy;\n"
            f"alter database {self.name} set jit = off;\n"
            "select current_setting('server_version');\n",
            self.deadline.bound("the smoke database was made"),
        )
        self.evidence.emit("database_made", name=self.name, server_version=version)

    def drop(self):
        end = time.monotonic() + DROP_RETRY_SECONDS
        while True:
            try:
                self.sql(self.admin, f"drop database if exists {self.name} with (force);\n", STEP_SECONDS)
                break
            except Failed:
                if time.monotonic() >= end:
                    raise
                time.sleep(0.25)
        left = self.sql(
            self.admin,
            "select count(*) from pg_catalog.pg_database where datname = :'name';\n",
            STEP_SECONDS,
            name=self.name,
        )
        if left != "0":
            raise Failed(f"database {self.name} is still there after its drop")

    def rows(self, session, when):
        listed = json.loads(self.sql(self.own, ROWS, self.deadline.bound("the rows were read"), session=session))
        rows, observed = {}, []
        for row in listed:
            content = b""
            for piece in row["pieces"]:
                if piece["start"] != len(content):
                    raise Failed(f"{when}: a part of row {row['path']} starts at {piece['start']}, not at {len(content)}")
                content += bytes.fromhex(piece["hex"])
            if row["byte_len"] != len(content):
                raise Failed(f"{when}: row {row['path']} records {row['byte_len']} bytes and holds {len(content)}")
            rows[row["path"]] = content
            observed.append({
                "path": row["path"], "byte_len": row["byte_len"], "mtime_ms": row["mtime_ms"],
                "sha256": hashlib.sha256(content).hexdigest(), "content": shown(content),
            })
        self.evidence.emit("sql_rows", when=when, rows=observed)
        return rows


class Session:
    def __init__(self, root, label):
        self.root, self.label = root, label
        self.id, self.claim = str(uuid.uuid4()), str(uuid.uuid4())
        self.given, self.pod = root / "given", root / "pod"
        self.private, self.config = self.pod / "private", self.pod / "config"
        self.transcript = self.config / "projects" / "-smoke-workspace" / f"{self.id}.jsonl"
        self.sources = self.transcript.with_name(f"{self.id}.envoy-sources.ndjson")
        self.given.mkdir(parents=True)

    def entry(self, source):
        return json_line({"session": self.id, "complete": True, "sources": [source]})

    def incomplete_entry(self):
        return json_line({"session": self.id, "complete": False, "sources": []})

    def words(self, origin, role, text):
        return json_line({
            "type": role, "uuid": str(uuid.uuid4()), "sessionId": origin, "message": {"role": role, "content": text},
        })

    def give(self, name, sources, words):
        (self.given / f"{name}.sources").write_bytes(sources)
        (self.given / f"{name}.words").write_bytes(words)


class Launcher:
    def __init__(self, run, session, generation):
        self.run, self.session, self.generation = run, session, generation
        self.at = f"{session.label}, generation {generation}"
        self.control = session.root / f"g{generation}"
        self.log = self.control / "launcher.log"
        self.child, self.exit, self.socket, self.incarnation = None, None, None, None
        self.acknowledged, self.requests, self.ended = b"", 0, False
        self.control.mkdir()
        session.private.mkdir(parents=True)
        token, token_file = secrets.token_hex(32), self.control / "token"
        run.evidence.hide(token, "<launcher token>")
        token_file.write_text(token + "\n")
        for name in ("steps", "done"):
            os.mkfifo(self.control / name, 0o600)
        self.steps = os.open(self.control / "steps", os.O_RDWR)
        self.done = os.open(self.control / "done", os.O_RDWR)
        with socket.create_server(("127.0.0.1", 0)) as listener, open(self.log, "wb") as log:
            command = [
                str(run.binary), "launcher", "--connect", f"tcp://127.0.0.1:{listener.getsockname()[1]}",
                "--sandbox", SANDBOX, "--pod-uid", POD_UID, "--token-file", str(token_file),
                "--role", ROLE, "--private-dir", str(session.private),
            ]
            env = {"PATH": os.environ["PATH"], "HOME": str(self.control), "TMPDIR": str(self.control), "LANG": "C.UTF-8"}
            self.process = subprocess.Popen(
                command, stdin=subprocess.DEVNULL, stdout=log, stderr=log, env=env, cwd=self.control, start_new_session=True,
            )
            run.launchers.append(self)
            run.evidence.emit("launcher_started", at=self.at, pid=self.process.pid, command=command)
            self.conn = self.accept(listener)
        self.reader = self.conn.makefile("rb")
        hello = self.receive("the launcher's hello")
        self.check(
            "the hello carries the token, sandbox, role and pod of the command line",
            {key: hello.get(key) for key in ("type", "token", "sandbox", "role", "podUid")},
            {"type": "launcher_hello", "token": token, "sandbox": SANDBOX, "role": ROLE, "podUid": POD_UID},
        )
        self.owner = f"{hello['launcherId']}-{generation}"
        self.send({"type": "launcher_hello_ack"})
        self.check("a new launcher runs nothing", self.receive("the launcher's first state"), {"type": "launcher_state"})

    def check(self, name, got, want):
        self.run.evidence.check(f"{self.at}: {name}", got, want)

    def accept(self, listener):
        end = time.monotonic() + self.run.deadline.bound("the launcher connected")
        listener.settimeout(0.2)
        while time.monotonic() < end:
            if self.process.poll() is not None:
                raise Failed(f"{self.at}: the launcher exited {self.process.returncode} before it connected")
            with contextlib.suppress(TimeoutError):
                return listener.accept()[0]
        raise Failed(f"{self.at}: the launcher did not connect")

    def frame(self, channel, direction, raw):
        self.run.evidence.emit("frame", at=self.at, channel=channel, direction=direction, raw=shown(raw.rstrip(b"\n")))

    def send(self, frame):
        raw = json_line(frame)
        self.frame("tcp", "to launcher", raw)
        self.conn.settimeout(self.run.deadline.bound(f"{frame['type']} was sent"))
        self.conn.sendall(raw)

    def receive(self, what):
        self.conn.settimeout(self.run.deadline.bound(what))
        try:
            raw = self.reader.readline(MAX_FRAME_BYTES + 1)
        except TimeoutError:
            raise Failed(f"{self.at}: no frame came while the driver waited for {what}") from None
        if not raw.endswith(b"\n"):
            raise Failed(f"{self.at}: the connection ended or passed the frame limit before {what}")
        self.frame("tcp", "from launcher", raw)
        frame = json.loads(raw)
        if frame["type"] == "launcher_state":
            self.child = frame.get("child", {}).get("pid", self.child)
            self.exit = frame.get("lastExit", self.exit)
        return frame

    def ask(self, command):
        answer = f"{command['type']}_result"
        self.send(command)
        while (frame := self.receive(answer))["type"] != answer:
            if frame["type"] != "launcher_state":
                raise Failed(f"{self.at}: got {frame['type']} while the driver waited for {answer}")
        return frame

    def start(self):
        session, identity = self.session, f"start-{self.generation}"
        command = {
            "type": "launcher_start", "id": identity, "generation": self.generation, "claim": session.claim,
            "argv": ["/bin/sh", "-c", CHILD],
            "env": [
                f"CLAUDE_CONFIG_DIR={session.config}",
                f"LEGION_CLAUDE_SESSION_ID={session.id}",
                "OMP_SESSION_STORAGE=sql",
                f"OMP_SESSION_SQL_DSN_FILE={self.run.dsn_file}",
                f"SMOKE_CONTROL={self.control}",
                f"SMOKE_GIVEN={session.given}",
                f"SMOKE_TRANSCRIPT={session.transcript}",
                f"SMOKE_SOURCES={session.sources}",
            ],
        }
        if self.generation > 1:
            command["resumeFile"] = str(session.transcript)
        self.check(
            "the launcher starts the child",
            self.ask(command),
            {"type": "launcher_start_result", "id": identity, "ok": True, "runningGeneration": self.generation},
        )
        self.await_child("ready")
        self.socket = (self.control / "socket").read_text()
        found = {name: read_if_there(self.control / name) for name in ("transcript", "sources")}
        self.run.evidence.emit("child_found", at=self.at, **shown(found))
        return found

    def await_child(self, want):
        end = time.monotonic() + self.run.deadline.bound(f"the child said {want!r}")
        while b"\n" not in self.acknowledged:
            if time.monotonic() >= end:
                raise Failed(f"{self.at}: the child did not say {want!r}")
            if select.select([self.done], [], [], 0.2)[0]:
                self.acknowledged += os.read(self.done, 4096)
            elif not Path(f"/proc/{self.child}").exists():
                raise Failed(f"{self.at}: the child ended before it said {want!r}")
        said, _, self.acknowledged = self.acknowledged.partition(b"\n")
        self.check(f"the child says {want!r}", said, want.encode())

    def step(self, verb, name):
        os.write(self.steps, f"{verb} {name}\n".encode())
        self.await_child(f"{verb} {name}")

    def keeper(self, **request):
        self.requests += 1
        request = {"requestId": f"g{self.generation}-{self.requests}", "sessionId": self.session.id, **request}
        raw = json_line(request)
        self.frame("keeper", "to launcher", raw)
        with socket.socket(socket.AF_UNIX) as conn:
            conn.settimeout(self.run.deadline.bound("the keeper answered"))
            conn.connect(self.socket)
            conn.sendall(raw)
            answer = conn.makefile("rb").readline()
        if not answer.endswith(b"\n"):
            raise Failed(f"{self.at}: the keeper closed its socket without an answer")
        self.frame("keeper", "from launcher", answer)
        reply = json.loads(answer)
        self.check("the keeper answers this request", reply["requestId"], request["requestId"])
        return reply

    def save(self, when, words, entries):
        reply = self.keeper(operation="capability")
        self.check(
            f"{when}, the keeper is ready and owns the session",
            {key: reply.get(key) for key in ("kind", "sessionId", "generation", "owner", "transcriptFile")},
            {
                "kind": "ready", "sessionId": self.session.id, "generation": str(self.generation),
                "owner": self.owner, "transcriptFile": str(self.session.transcript),
            },
        )
        self.incarnation = reply["incarnation"]
        self.saved(when, words, entries)

    def saved(self, when, words, entries):
        session = self.session
        rows = self.run.database.rows(session.id, f"{self.at}: {when}")
        self.check(f"{when}, the table holds exactly these source entries", unfenced(rows.get(str(session.sources), b"")), entries)
        self.check(f"{when}, the table holds exactly these words", unfenced(rows.get(str(session.transcript), b"")), words)
        state = json.loads(rows.get(f".legion-keeper/{session.claim}/{session.id}", b"{}"))
        files = state.get("files", {})
        self.check(
            f"{when}, the ownership row names this opening, its files and the transcript's length",
            {
                "fence": state.get("fence"), "transcript": files.get("transcript"), "sources": files.get("sources"),
                "transcriptBytes": state.get("transcriptBytes"), "unfencedWrite": state.get("unfencedWrite"),
                "sourcesPending": state.get("sourcesPending", False),
            },
            {
                "fence": {"claim": session.claim, "session": session.id, "generation": self.generation, "owner": self.owner},
                "transcript": str(session.transcript), "sources": str(session.sources),
                "transcriptBytes": len(rows[str(session.transcript)]), "unfencedWrite": None, "sourcesPending": False,
            },
        )
        return rows

    def confirm(self, words):
        path = str(self.session.transcript)
        start = self.session.transcript.read_bytes().index(words)
        place = {
            "kind": "bytes", "fileId": path, "startByte": start, "endByteExclusive": start + len(words),
            "digest": hashlib.sha256(words).hexdigest(),
        }
        binding = {"sessionId": self.session.id, "journalId": "smoke"}
        journal = {"journalId": "smoke", "incarnation": self.incarnation}
        row = {"binding": binding, "journal": journal, "location": place}
        reply = self.keeper(rows=[row])
        fence = {"kind": "keeper", "generation": str(self.generation), "owner": self.owner}
        self.check(
            "the keeper gives a receipt for the newest saved line",
            {"kind": reply["kind"], "receipts": reply.get("receipts")},
            {"kind": "committed", "receipts": [{"binding": binding, "journal": journal, "frontier": place, "fence": fence}]},
        )
        wrong = {**row, "location": {**place, "digest": hashlib.sha256(b"").hexdigest()}}
        refused = self.keeper(rows=[wrong])
        self.check(
            "the keeper gives no receipt for a wrong digest",
            {"kind": refused["kind"], "receipts": refused.get("receipts")},
            {"kind": "unavailable", "receipts": None},
        )

    def restored(self, words, entries):
        found = self.start()
        rows = self.saved("after the restore", words, entries)
        self.check("the child finds the transcript as its row holds it", found["transcript"], rows[str(self.session.transcript)])
        self.check("the child finds exactly the known source entries", found["sources"], entries)
        return found

    def stop(self, words, entries):
        identity = f"stop-{self.generation}"
        self.check(
            "the launcher stops the child",
            self.ask({"type": "launcher_stop", "id": identity, "generation": self.generation, "graceMs": STOP_GRACE_MS}),
            {"type": "launcher_stop_result", "id": identity, "ok": True},
        )
        while self.exit is None:
            self.receive("the state of the stopped generation")
        self.check(
            "the stop ended the child",
            self.exit,
            {"generation": self.generation, "code": -1, "signal": "terminated"},
        )
        self.process.terminate()
        status = self.process.wait(timeout=self.run.deadline.bound("the launcher exited"))
        self.check("the launcher exits 0 on SIGTERM", status, 0)
        self.check("no process of the launcher is left", session_members(self.process.pid), [])
        self.ended = True
        self.release()
        self.saved("after the stop", words, entries)
        shutil.rmtree(self.session.pod)
        self.check("the pod's files are gone", self.session.pod.exists(), False)

    def release(self):
        os.close(self.steps)
        os.close(self.done)
        self.run.evidence.emit("launcher_log", at=self.at, lines=shown(self.log.read_bytes()).splitlines())

    def destroy(self):
        if self.ended:
            return
        self.ended = True
        for pid in session_members(self.process.pid):
            with contextlib.suppress(ProcessLookupError):
                os.kill(pid, signal.SIGKILL)
        self.process.wait(timeout=STEP_SECONDS)
        self.release()


class Run:
    def __init__(self, evidence, database, deadline, binary, scratch):
        self.evidence, self.database, self.deadline = evidence, database, deadline
        self.binary, self.scratch, self.launchers = binary, scratch, []
        self.dsn_file = scratch / "database-url"
        self.dsn_file.write_text(database.launcher_url + "\n")

    def clean_up(self):
        faults = []
        steps = [("a launcher", launcher.destroy) for launcher in self.launchers]
        steps += [("the smoke database", self.database.drop), ("the scratch directory", lambda: shutil.rmtree(self.scratch))]
        for what, act in steps:
            try:
                act()
            except Exception as error:
                faults.append(f"cleanup of {what}: {type(error).__name__}: {error}")
        self.evidence.emit("cleanup", database=self.database.name, scratch=str(self.scratch), faults=faults)
        return faults


def source_list_survives(run, root, label, entries_left):
    session = Session(root, label)
    first, extra = str(uuid.uuid4()), str(uuid.uuid4())
    entries = [session.entry(first), session.entry(extra)]
    opening = (
        session.words(first, "user", "Original words of the first source session: déjà vu, 漢字.")
        + session.words(session.id, "assistant", "An answer to them.")
    )
    extended = session.words(extra, "user", "Original words of the extra source session.")
    later = session.words(session.id, "user", "Words added after the source list was cut.")
    words, known = opening + extended, b"".join(entries)
    left = b"".join(entries[:entries_left])
    marked = known + session.incomplete_entry()
    session.give("opening", entries[0], opening)
    session.give("extra", entries[1], extended)
    session.give("later", left, later)

    launcher = Launcher(run, session, 1)
    launcher.check("the first child finds no saved file", launcher.start(), {"transcript": None, "sources": None})
    launcher.step("add", "opening")
    launcher.save("after the first words", opening, entries[0])
    launcher.step("add", "extra")
    launcher.save("after the extra source session", words, known)
    launcher.confirm(extended)
    launcher.stop(words, known)

    launcher = Launcher(run, session, 2)
    found = launcher.restored(words, known)
    launcher.step("cut", "later")
    launcher.check(
        "the local list is cut and the local transcript is longer",
        {"sources": session.sources.read_bytes(), "transcript": session.transcript.read_bytes()},
        {"sources": left, "transcript": found["transcript"] + later},
    )
    launcher.save("after the cut", words + later, marked)
    launcher.confirm(later)
    launcher.stop(words + later, marked)

    launcher = Launcher(run, session, 3)
    launcher.restored(words + later, marked)
    launcher.save("after a save that follows the restore", words + later, marked)
    launcher.stop(words + later, marked)


def prerequisites():
    binary = os.environ.get("LEGION_SMOKE_BINARY", "")
    server = os.environ.get("LEGION_TEST_PG_DSN", "").strip()
    longest = Path(tempfile.gettempdir()) / "lcs-12345678" / "0" / "pod" / "private" / "g1" / "claude.sock"
    if not (os.path.isfile(binary) and os.access(binary, os.X_OK)):
        raise Unusable("LEGION_SMOKE_BINARY must name the built legion binary")
    if not server:
        raise Unusable("LEGION_TEST_PG_DSN must name an isolated test PostgreSQL server")
    if shutil.which("psql") is None:
        raise Unusable("psql must be on PATH")
    if not os.path.exists("/proc/self/stat"):
        raise Unusable("the driver finds the launcher's processes in /proc, which is not there")
    if len(os.fsencode(longest)) > MAX_SOCKET_PATH_BYTES:
        raise Unusable(f"TMPDIR is too long for the keeper's socket: {longest} passes {MAX_SOCKET_PATH_BYTES} bytes")
    return Path(binary).resolve(), server


def main():
    os.umask(0o077)
    sys.stdout.reconfigure(encoding="utf-8")
    evidence, deadline = Evidence(), Deadline()
    try:
        binary, server = prerequisites()
        database = Database(evidence, deadline, server)
    except Unusable as error:
        evidence.emit("verdict", passed=False, checks=0, faults=[f"not run: {error}"])
        return 2
    with open(binary, "rb") as content:
        evidence.emit("binary", path=str(binary), sha256=hashlib.file_digest(content, "sha256").hexdigest())

    signal.signal(signal.SIGTERM, lambda *_: sys.exit(128 + signal.SIGTERM))
    run = Run(evidence, database, deadline, binary, Path(tempfile.mkdtemp(prefix="lcs-")))
    faults = []
    try:
        database.create()
        for index, (label, entries_left) in enumerate(ENTRIES_LEFT_BY_CUT.items()):
            source_list_survives(run, run.scratch / str(index), label, entries_left)
    except Exception as error:
        faults.append(f"{type(error).__name__}: {error}")
        evidence.emit("failure", trace=traceback.format_exc().splitlines())
    finally:
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        faults += run.clean_up()
    evidence.emit("verdict", passed=not faults, checks=evidence.checks, faults=faults)
    return 1 if faults else 0


if __name__ == "__main__":
    sys.exit(main())
