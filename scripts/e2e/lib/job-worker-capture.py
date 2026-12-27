#!/usr/bin/env python3
"""Capture worker evidence for one manager Job invocation."""
import argparse
import codecs
import ctypes
import errno
import json
import os
from pathlib import Path
import re
import select
import signal
import subprocess
import sys
import time


PR_SET_CHILD_SUBREAPER = 36


class Unproved(Exception):
    pass


def arguments():
    parser = argparse.ArgumentParser()
    parser.add_argument("--worker-context", required=True)
    parser.add_argument("--namespace", required=True)
    parser.add_argument("--job", required=True)
    parser.add_argument("--manager-workload", required=True)
    parser.add_argument("--directory", type=Path, required=True)
    parser.add_argument("--parent-pid", type=int, default=0)
    parser.add_argument("--poll", type=float, default=1)
    parser.add_argument("--terminated-wait", type=float, default=30)
    parser.add_argument("--authoritative", required=True)
    parser.add_argument("--auxiliary", action="append", default=[])
    parser.add_argument("--expected-image", action="append", default=[])
    return parser.parse_args()


def state_of(obj, name):
    return next((row.get("state", {}) for row in obj.get("status", {}).get("containerStatuses", [])
                 if row.get("name") == name), {})


def terminated(obj, name):
    state = state_of(obj, name).get("terminated")
    return state if isinstance(state, dict) else None


class WorkerReaders:
    def __init__(self, folder, stopped):
        self.folder = folder
        self.stopped = stopped
        self.pid = os.getpid()
        self.readers = []
        self.serial = 0

    def acquire(self, command, label, merge=False):
        if self.stopped():
            raise Unproved("capture stopped before reader acquisition")
        self.serial += 1
        serial = self.serial
        output = self.folder / f"{serial}-{label}.out"
        error = self.folder / f"{serial}-{label}.err"
        with output.open("wb") as out, error.open("wb") as err:
            process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=out,
                                       stderr=subprocess.STDOUT if merge else err,
                                       start_new_session=True, close_fds=True)
            reader = {"process": process, "group": process.pid, "output": output, "error": error,
                      "sealed": False, "status": None, "started": time.monotonic()}
            self.readers.append(reader)
        return reader

    def exited(self, reader):
        if reader["sealed"]:
            return True
        return os.waitid(os.P_PID, reader["process"].pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None

    def discard(self, reader):
        if not reader["sealed"]:
            raise Unproved("cannot discard an unsettled reader")
        self.readers.remove(reader)
        reader["output"].unlink(missing_ok=True)
        reader["error"].unlink(missing_ok=True)

    def children(self, pid):
        task = Path("/proc", str(pid), "task")
        children = set()
        threads = list(task.iterdir())
        if not threads:
            raise OSError(errno.ESRCH, "owned process has no readable threads", str(pid))
        for thread in threads:
            children.update(int(value) for value in (thread / "children").read_bytes().split())
        leaders = []
        for child in children:
            status = Path("/proc", str(child), "status").read_bytes().splitlines()
            tgid = next(int(line.split()[1]) for line in status if line.startswith(b"Tgid:"))
            if tgid == child:
                leaders.append(child)
        return leaders

    def members(self, group, limit):
        other_leaders = {reader["process"].pid for reader in self.readers
                         if not reader["sealed"] and reader["process"].pid != group}
        pending = [(group, self.pid)]
        pending.extend((pid, self.pid) for pid in self.children(self.pid) if pid not in other_leaders)
        rows = {}
        while pending:
            if time.monotonic() >= limit:
                raise OSError(errno.ETIMEDOUT, "owned process discovery did not finish", str(group))
            pid, parent = pending.pop()
            if pid in rows:
                continue
            fields = Path("/proc", str(pid), "stat").read_bytes().rsplit(b") ", 1)[1].split()
            if int(fields[1]) != parent:
                raise OSError(errno.EAGAIN, "owned process changed parent during discovery", str(pid))
            rows[pid] = (fields[0], parent, int(fields[2]))
            if parent == self.pid and os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None:
                continue
            pending.extend((child, pid) for child in self.children(pid))
        if any(pid not in other_leaders and pid not in rows for pid in self.children(self.pid)):
            raise OSError(errno.EAGAIN, "owned process was adopted during discovery", str(group))
        return [(pid, state, parent) for pid, (state, parent, pgrp) in rows.items() if pgrp == group]

    def group_members(self, group, limit):
        try:
            return self.members(group, limit)
        except (OSError, ValueError, IndexError, StopIteration):
            return None

    def settle(self, reader):
        if reader["sealed"]:
            return reader["status"] is not None
        group = reader["group"]
        process = reader["process"]
        limit = time.monotonic() + 4.0
        if self.exited(reader):
            remaining = self.group_members(group, limit)
            if remaining is not None and all(pid == process.pid and state in (b"Z", b"X")
                                             for pid, state, _ in remaining):
                reader["sealed"] = True
                reader["group"] = None
                reader["status"] = process.wait(timeout=0.1)
                return True
        try:
            os.killpg(group, signal.SIGTERM)
        except ProcessLookupError:
            pass
        limit = time.monotonic() + 1.0
        while not self.exited(reader) and time.monotonic() < limit:
            time.sleep(0.01)
        try:
            os.killpg(group, signal.SIGKILL)
        except ProcessLookupError:
            pass
        limit = time.monotonic() + 4.0
        while time.monotonic() < limit:
            for pid, state, parent in self.group_members(group, limit) or ():
                if pid != process.pid and state in (b"Z", b"X") and parent == self.pid:
                    try:
                        os.waitpid(pid, os.WNOHANG)
                    except ChildProcessError:
                        pass
            remaining = self.group_members(group, limit) if self.exited(reader) else None
            if (remaining is not None
                    and all(pid == process.pid and state in (b"Z", b"X") for pid, state, _ in remaining)):
                reader["sealed"] = True
                reader["group"] = None
                reader["status"] = process.wait(timeout=0.1)
                return True
            time.sleep(0.01)
        return False

    def settle_adopted(self):
        limit = time.monotonic() + 4.0
        owned = {reader["process"].pid for reader in self.readers if not reader["sealed"]}
        while time.monotonic() < limit:
            try:
                os.waitid(os.P_ALL, 0, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            except ChildProcessError as err:
                if err.errno == errno.ECHILD:
                    return True
                raise
            try:
                adopted = [pid for pid in self.children(self.pid) if pid not in owned]
            except (OSError, ValueError, IndexError, StopIteration):
                time.sleep(0.01)
                continue
            for pid in adopted:
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                try:
                    terminal = os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
                    if terminal is not None:
                        os.waitpid(pid, 0)
                except ChildProcessError:
                    pass
            time.sleep(0.01)
        return False

    def settle_all(self):
        good = True
        for reader in self.readers:
            try:
                if not self.settle(reader):
                    good = False
            except (OSError, ValueError, ChildProcessError):
                good = False
        try:
            if not self.settle_adopted():
                good = False
        except (OSError, ValueError, ChildProcessError):
            good = False
        return good


class WorkerEvidence:
    def __init__(self, options, readers):
        self.options = options
        self.readers = readers
        self.command = ["kubectl", "--context", options.worker_context, "-n", options.namespace]
        self.containers = [options.authoritative, *options.auxiliary]
        self.attempts = {}
        self.controller_uid = None
        self.watch = None
        self.next_watch = 0
        self.finish = None
        self.finish_deadline = None
        self.control = b""
        self.interval = max(options.poll, 0.05)
        self.watch_failure = ""

    def poll_control(self):
        while True:
            try:
                chunk = os.read(sys.stdin.fileno(), 4096)
            except BlockingIOError:
                return False
            if not chunk:
                return True
            self.control += chunk
            while b"\n" in self.control:
                line, self.control = self.control.split(b"\n", 1)
                parts = line.decode("utf-8").split()
                if not parts:
                    continue
                if parts[0] == "stop":
                    return True
                if parts[0] != "finish":
                    raise Unproved("unexpected collector control message")
                fields = dict(token.split("=", 1) for token in parts[1:] if "=" in token)
                keys = ("succeeded", "failed", "active", "uncounted_s", "uncounted_f")
                if any(key not in fields for key in keys):
                    raise Unproved("manager finish message omits labeled counters")
                self.finish = {key: fields[key] for key in keys}
                for key in ("succeeded", "failed", "active"):
                    self.finish[key] = int(fields[key] or "0")
                self.finish["complete"] = any(token.startswith("Complete:") for token in parts[1:])
                self.finish_deadline = time.monotonic() + self.options.terminated_wait

    def ordered(self):
        values = sorted(self.attempts.values(), key=lambda row: row["created"])
        if len(values) > 1 and values[-1]["created"] == values[-2]["created"]:
            raise Unproved("attempt timestamps do not establish a unique newest attempt")
        return values

    def handle_event(self, document):
        if not isinstance(document, dict) or document.get("type") not in ("ADDED", "MODIFIED", "DELETED"):
            raise Unproved("worker watch returned no Pod event")
        obj = document.get("object", {})
        if obj.get("kind") != "Pod":
            raise Unproved("worker watch returned a non-Pod object")
        meta = obj.get("metadata", {})
        refs = [ref for ref in meta.get("ownerReferences", []) if ref.get("kind") == "Job"
                and ref.get("name") == self.options.job and ref.get("controller") is True]
        if not refs:
            return
        mark = (meta.get("annotations") or {}).get("kueue.x-k8s.io/workload")
        if mark != self.options.manager_workload:
            raise Unproved("worker pod kueue.x-k8s.io/workload is absent or differs from manager invocation")
        controller_uid = refs[0].get("uid") if len(refs) == 1 else None
        if not isinstance(controller_uid, str) or not controller_uid:
            raise Unproved("worker pod has no controller UID")
        if self.controller_uid is None:
            self.controller_uid = controller_uid
        elif controller_uid != self.controller_uid:
            raise Unproved("conflicting remote controller UID in worker pod event")
        uid, name, created = (meta.get(key) for key in ("uid", "name", "creationTimestamp"))
        if (not isinstance(uid, str) or not re.fullmatch(r"[A-Za-z0-9-]+", uid)
                or not isinstance(name, str) or not re.fullmatch(r"[a-z0-9.-]+", name)
                or not isinstance(created, str) or not created):
            raise Unproved("worker pod lacks stable attempt identity")
        attempt = self.attempts.setdefault(uid, {"uid": uid, "name": name, "created": created,
                                               "object": obj, "deleted": False, "logs": {}})
        if attempt["name"] != name or attempt["created"] != created:
            raise Unproved("attempt identity changed")
        attempt["object"] = obj
        attempt["deleted"] = attempt["deleted"] or document["type"] == "DELETED"
        self.ensure_logs(attempt)

    def ensure_logs(self, attempt):
        if attempt["deleted"]:
            return
        now = time.monotonic()
        for name in self.containers:
            state = state_of(attempt["object"], name)
            if "running" not in state and "terminated" not in state:
                continue
            ended = "terminated" in state
            slot = attempt["logs"].get(name)
            if slot is not None:
                reader = slot["current"]
                if not reader["sealed"]:
                    continue
                if ended and slot["final_attempted"]:
                    if name != self.options.authoritative or slot["final"] is not None or now < slot["next_open"]:
                        continue
                if not ended and now < slot["next_open"]:
                    continue
            command = [*self.command, "logs", "pod/" + attempt["name"], "-c", name, "--tail=-1"]
            if not ended:
                command.append("--follow")
            reader = self.readers.acquire(command, f"{attempt['uid']}-{name}", merge=True)
            if slot is None:
                slot = {"kept": None, "final": None}
                attempt["logs"][name] = slot
            slot.update(current=reader, final_attempted=ended, current_final=ended,
                        next_open=now + self.interval)

    def reap_logs(self):
        for attempt in self.attempts.values():
            for slot in attempt["logs"].values():
                reader = slot["current"]
                if not reader["sealed"] and self.readers.exited(reader):
                    if not self.readers.settle(reader):
                        raise Unproved("completed log-reader group did not settle")
                    if reader["status"] == 0:
                        slot["kept"] = reader
                        if slot["current_final"]:
                            slot["final"] = reader
            self.ensure_logs(attempt)

    def watch_tick(self):
        if self.watch is None:
            if time.monotonic() < self.next_watch:
                return
            reader = self.readers.acquire([*self.command, "get", "pods", "-l", "job-name=" + self.options.job,
                                           "--watch", "--output-watch-events", "-o", "json"], "watch")
            self.watch = {"reader": reader, "offset": 0, "text": "", "decoder": codecs.getincrementaldecoder("utf-8")()}
        watch = self.watch
        with watch["reader"]["output"].open("rb") as src:
            src.seek(watch["offset"])
            data = src.read(65536)
            watch["offset"] = src.tell()
        watch["text"] += watch["decoder"].decode(data)
        decoder = json.JSONDecoder()
        while watch["text"].strip():
            watch["text"] = watch["text"].lstrip()
            try:
                obj, used = decoder.raw_decode(watch["text"])
            except json.JSONDecodeError:
                break
            watch["text"] = watch["text"][used:]
            self.handle_event(obj)
        if self.readers.exited(watch["reader"]):
            reader = watch["reader"]
            if watch["offset"] < reader["output"].stat().st_size:
                return
            if not self.readers.settle(reader):
                raise Unproved("worker watch group did not settle")
            watch["text"] += watch["decoder"].decode(b"", final=True)
            if reader["status"] != 0 or watch["text"].strip():
                with reader["error"].open("r", encoding="utf-8", errors="replace") as src:
                    failure = f"worker pod watch exited {reader['status']}: " + src.read(65536).strip()
                if watch["text"].strip():
                    failure += " (incomplete JSON evidence)"
                if failure != self.watch_failure:
                    print("worker capture: " + failure, file=sys.stderr)
                self.watch_failure = failure
                self.next_watch = time.monotonic() + self.interval
            else:
                self.next_watch = max(time.monotonic(), reader["started"] + self.interval)
            self.readers.discard(reader)
            self.watch = None

    def select_authoritative(self):
        if self.finish is None:
            return None, "manager has not requested final evidence"
        if self.finish["active"] or self.finish["uncounted_s"] or self.finish["uncounted_f"]:
            return None, "manager still reports active or uncounted attempts"
        attempts = self.ordered()
        if not attempts:
            return None, "no worker attempt observed"
        phases = [row["object"].get("status", {}).get("phase") for row in attempts]
        succeeded = sum(phase == "Succeeded" for phase in phases)
        failed = sum(phase == "Failed" or (row["deleted"] and phase != "Succeeded")
                     for phase, row in zip(phases, attempts))
        if succeeded + failed != len(attempts):
            return None, "worker attempt terminal state is incomplete"
        if succeeded != self.finish["succeeded"] or failed != self.finish["failed"]:
            return None, "manager counts require worker attempts not yet accounted for"
        newest = attempts[-1]
        if (phases[-1] == "Succeeded") != self.finish["complete"]:
            return None, "newest worker attempt phase does not match manager result"
        if terminated(newest["object"], self.options.authoritative) is None:
            if newest["deleted"]:
                raise Unproved("newest worker attempt retired before authoritative evidence was captured")
            return None, "newest authoritative container has no terminated state"
        slot = newest["logs"].get(self.options.authoritative)
        if slot is None or slot["kept"] is None:
            if newest["deleted"] and (slot is None or slot["current"]["sealed"]):
                raise Unproved("newest worker attempt retired before authoritative evidence was captured")
            return None, "newest authoritative log is not captured"
        if not slot["current"]["sealed"]:
            return None, "authoritative log reader is still active"
        if not newest["deleted"] and slot["final"] is None:
            return None, "awaiting complete post-termination authoritative log"
        return newest, ""

    def publish(self, attempt):
        folder = self.options.directory
        status = attempt["object"].get("status", {})
        images = [(row.get("name"), row.get("imageID")) for row in
                  status.get("initContainerStatuses", []) + status.get("containerStatuses", [])]
        image_map = dict(images)
        required = self.options.expected_image or self.containers
        if any(not image_map.get(name) for name in required) or any(not name or not image for name, image in images):
            raise Unproved("missing container imageID in newest attempt")
        term = terminated(attempt["object"], self.options.authoritative)
        (folder / "pod").write_text(attempt["name"] + "\n", encoding="utf-8")
        (folder / "uid").write_text(attempt["uid"] + "\n", encoding="utf-8")
        (folder / "terminated").write_text(term.get("reason", "") + "\n", encoding="utf-8")
        summary = []
        for row in self.ordered():
            ended = terminated(row["object"], self.options.authoritative) or {}
            summary.append(row["name"] + "=" + row["object"].get("status", {}).get("phase", "") + "/" + ended.get("reason", ""))
        (folder / "attempts").write_text(" ".join(summary) + "\n", encoding="utf-8")
        (folder / "images").write_text("".join(f"{name}={image}\n" for name, image in images), encoding="utf-8")
        for name in self.containers:
            slot = attempt["logs"].get(name)
            if slot is None:
                (folder / f"{name}.status").write_text("1\n", encoding="utf-8")
                (folder / f"{name}.log").write_text("container never started\n", encoding="utf-8")
                continue
            reader = slot["final"] or slot["kept"] or slot["current"]
            (folder / f"{name}.status").write_text(str(reader["status"]) + "\n", encoding="utf-8")
            reader["output"].replace(folder / f"{name}.log")


def main():
    options = arguments()
    folder = options.directory
    if not folder.is_dir():
        raise Unproved("invocation did not create evidence directory")
    signal.signal(signal.SIGCHLD, signal.SIG_DFL)
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != 0:
        raise Unproved("prctl(PR_SET_CHILD_SUBREAPER) failed: " + os.strerror(ctypes.get_errno()))
    stopped = False

    def on_stop(_number, _frame):
        nonlocal stopped
        stopped = True

    for number in (signal.SIGINT, signal.SIGHUP, signal.SIGTERM):
        if signal.getsignal(number) != signal.SIG_IGN:
            signal.signal(number, on_stop)
    os.set_blocking(sys.stdin.fileno(), False)

    def cancelled():
        return stopped or bool(options.parent_pid and os.getppid() != options.parent_pid)

    owner = WorkerReaders(folder, cancelled)
    evidence = WorkerEvidence(options, owner)
    selected = None
    rc = 2
    (folder / "unsettled").write_text("readers active\n", encoding="utf-8")
    try:
        while not cancelled():
            if evidence.poll_control():
                break
            evidence.reap_logs()
            evidence.watch_tick()
            if evidence.finish is not None:
                selected, reason = evidence.select_authoritative()
                if selected is not None:
                    break
                if time.monotonic() >= evidence.finish_deadline:
                    raise Unproved(reason)
            select.select([sys.stdin.fileno()], [], [], 0.02)
    except (Unproved, OSError, ValueError, KeyError, TypeError, AttributeError) as err:
        print("worker capture: " + str(err), file=sys.stderr)
    finally:
        settled = owner.settle_all()
        if settled:
            (folder / "settled").write_text("all acquired readers settled\n", encoding="utf-8")
            (folder / "unsettled").unlink()
        else:
            print("worker capture: reader settlement unproved; keep Job and work", file=sys.stderr)
    if settled and selected is not None and not cancelled():
        try:
            evidence.publish(selected)
            rc = 0
        except (Unproved, OSError, ValueError, TypeError) as err:
            print("worker capture: " + str(err), file=sys.stderr)
    (folder / "exited").write_text(str(rc) + "\n", encoding="utf-8")
    return rc


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (Unproved, OSError) as error:
        print("worker capture: " + str(error), file=sys.stderr)
        raise SystemExit(2)
