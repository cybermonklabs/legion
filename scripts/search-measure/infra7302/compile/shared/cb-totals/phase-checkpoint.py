#!/usr/bin/env python3
import argparse
import datetime
import importlib.util
import json
import os
from pathlib import Path
import re
import selectors
import signal
import subprocess
import sys
import time
import uuid


sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("ci_step_checkpoint", HERE.parent / "ci-step/checkpoint.py")
CHECKPOINT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CHECKPOINT)
STORE_BOUND = ("timeout", "--kill-after=10s", "900s")


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def write_new_json(path, value):
    with path.open("x") as stream:
        stream.write(json.dumps(value, sort_keys=True, indent=2) + "\n")


def identity(args):
    output = Path(args.output)
    here_head = subprocess.check_output(["git", "-C", str(HERE), "rev-parse", "HEAD"], text=True).strip()
    actual = subprocess.check_output(["git", "-C", args.tree, "rev-parse", "HEAD"], text=True).strip()
    names = Path(args.names)
    controls = Path(args.controls) if args.controls else None
    paths = [names, HERE / "run.sh", HERE / "local-mutation.sh", HERE / "summarize.sh",
             Path(__file__).resolve(), HERE.parent / "ci-step/checkpoint.py"]
    if controls:
        paths.append(controls)
        for line in controls.read_text().splitlines():
            if line.strip():
                paths.append((controls.parent / line.split("\t")[0]).resolve(strict=True))
    value = {
        "schema": "cb-phase-identity-v1", "attempt": uuid.uuid4().hex,
        "created_at": now(), "actual_head": actual, "expected_head": args.head,
        "measurement_head": here_head, "group": output.name,
        "inputs": [{"path": str(path), "sha256": CHECKPOINT.digest(path)} for path in dict.fromkeys(paths)],
        "run": {key: os.environ.get(env) for key, env in (
            ("job_name", "PROOF_JOB_NAME"), ("job_uid", "PROOF_JOB_UID"),
            ("pod_name", "PROOF_POD_NAME"), ("pod_uid", "PROOF_POD_UID"),
            ("namespace", "PROOF_NAMESPACE"), ("image", "PROOF_IMAGE"),
        )},
        "errors": [],
    }
    if (not re.fullmatch(r"[0-9a-f]{40}", args.head) or actual != args.head
            or not re.fullmatch(r"[0-9a-f]{40}", here_head)
            or any(not entry for entry in value["run"].values())):
        value["errors"].append("source/measurement head or runner Job/Pod/image identity is unavailable or inconsistent")
    write_new_json(output / "checkpoint-identity.json", value)
    return 0


def evidence_files(output, phase):
    names = ["checkpoint-identity.json", "steps.tsv", "command.txt", "targets.txt", f"{phase}.log"]
    run = phase.removesuffix("-proof").removesuffix("-identity") if phase.startswith("restored-") else phase
    for leaf in ("command.txt", "command.exit", "raw.exit", "restore.exit", "restore.log", "bep.json",
                 "collection.tsv", "mutation.commit", "mutation.tree", "mutation.commit-object.txt",
                 "mutation.diff", "mutation.pack", "names.txt"):
        names.append(f"{run}/{leaf}")
    for path in sorted((output / run).glob("api_test*/test.log")):
        names.append(path.relative_to(output).as_posix())
    for path in sorted((output / run).glob("api_test*/test.outputs/shard-tests.txt")):
        names.append(path.relative_to(output).as_posix())
    if phase.endswith("-proof"):
        names.append(f"restored-proofs/{run}/summary.md")
    return list(dict.fromkeys(names))


def group_processes(pgid):
    found = []
    for path in Path("/proc").glob("[0-9]*/stat"):
        try:
            fields = path.read_text().rsplit(") ", 1)[1].split()
            if int(fields[2]) == pgid:
                found.append({"pid": int(path.parent.name), "parent": int(fields[1]),
                              "session": int(fields[3]), "state": fields[0]})
        except (FileNotFoundError, ProcessLookupError):
            continue
    return found


def process_identity(pid):
    try:
        fields = Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()
    except (FileNotFoundError, ProcessLookupError):
        return None
    return int(fields[1]), int(fields[2]), int(fields[3])


def owned_group(pgid, owner):
    if pgid <= 1 or pgid in {os.getpgrp(), os.getpgid(owner)}:
        raise ValueError("command process group is not separate from its owner")
    session = os.getsid(owner)
    process = process_identity(pgid)
    if process is not None and process != (owner, pgid, session):
        raise ValueError("command process is not a separate owned group leader")
    members = group_processes(pgid)
    if any(member["session"] != session for member in members):
        raise ValueError("command process group is outside its owner's session")
    leader = next((member for member in members if member["pid"] == pgid), None)
    if leader is not None:
        if leader["parent"] != owner:
            raise ValueError("command process group leader is not an owned child")
    elif not members:
        try:
            os.killpg(pgid, 0)
        except ProcessLookupError:
            return None
        raise ValueError("command process group ownership could not be verified")
    return session


def cleanup_group(pgid, session=None):
    result = {"process_group": pgid, "term_sent": False, "kill_sent": False,
              "live_processes": [], "observation_complete": True}
    if pgid is None:
        return result

    def live_members():
        try:
            os.killpg(pgid, 0)
        except ProcessLookupError:
            return []
        members = group_processes(pgid)
        if not members or session is None or any(member["session"] != session for member in members):
            raise ValueError("command process group ownership could not be verified")
        return sorted(member["pid"] for member in members if member["state"] != "Z")

    try:
        for sig, grace, key in ((signal.SIGTERM, 10, "term_sent"), (signal.SIGKILL, 1, "kill_sent")):
            if not live_members():
                break
            try:
                os.killpg(pgid, sig)
                result[key] = True
            except ProcessLookupError:
                break
            end = time.monotonic() + grace
            while live_members() and time.monotonic() < end:
                time.sleep(0.025)
        result["live_processes"] = live_members()
    except (OSError, ValueError) as error:
        result.update(observation_complete=False, error=str(error))
    return result


class Phase:
    def __init__(self, args):
        self.owner = os.getppid()
        self.output = Path(args.output)
        self.phase = args.phase
        self.identity = json.loads(Path(args.identity).read_text())
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", self.phase):
            raise ValueError("phase must be one safe path component")
        self.root = self.output / "checkpoints" / self.identity["attempt"] / self.phase
        self.root.mkdir(parents=True, exist_ok=False)
        self.prefix = f"cb-totals/{self.identity['attempt']}/{self.phase}"
        self.sequence = 0
        self.pgid = None
        self.session = None
        self.command_pid = None
        self.interruption = None
        self.previous = None
        self.payloads = {}
        self.failed = False

    def changed(self):
        facts = []
        for name in evidence_files(self.output, self.phase):
            try:
                entry = (self.output / name).lstat()
                facts.append((name, entry.st_size, entry.st_mtime_ns))
            except FileNotFoundError:
                pass
        return facts

    def capture(self, event, raw_exit=None, cleanup=None):
        observed = self.changed()
        name = f"{self.sequence:06d}-{event}"
        self.sequence += 1
        dest = self.root / name
        dest.mkdir()
        prefix = f"{self.prefix}/{name}"
        receipt = {
            "schema": "cb-phase-checkpoint-v1", "event": event, "phase": self.phase,
            "sequence": self.sequence - 1, "created_at": now(), "identity": self.identity,
            "phase_status": "completed" if event == "complete" else "incomplete",
            "raw_exit": raw_exit, "verdict": "no-verdict", "files": [],
            "errors": list(self.identity["errors"]),
        }
        if cleanup is not None:
            receipt["cleanup"] = cleanup
            if not cleanup["observation_complete"] or cleanup["live_processes"]:
                receipt["errors"].append("owned command cleanup could not establish group teardown")
        complete = not receipt["errors"]
        required = {"checkpoint-identity.json", "steps.tsv"}
        if event != "start":
            required.add(f"{self.phase}.log")
        for leaf in evidence_files(self.output, self.phase):
            source = self.output / leaf
            try:
                info = source.lstat()
                version = (info.st_ino, info.st_size, info.st_mtime_ns)
            except FileNotFoundError:
                if leaf not in required:
                    continue
                version = None
            previous = self.payloads.get(leaf)
            if previous and previous[0] == version:
                entry = dict(previous[1])
            else:
                entry = {"name": leaf, "object": f"{prefix}/{leaf}", "store": None}
                frozen = dest / leaf
                frozen.parent.mkdir(parents=True, exist_ok=True)
                try:
                    entry.update(CHECKPOINT.snapshot(source, frozen, at_open=True))
                except FileNotFoundError:
                    entry["status"] = "missing"
                except (OSError, ValueError) as error:
                    entry.update(status="unavailable", error=str(error))
                else:
                    entry["status"] = "present"
                    entry["store"] = CHECKPOINT.put(os.environ.get("RT_STORE"), frozen, entry["object"], command_prefix=STORE_BOUND)
                self.payloads[leaf] = (version, dict(entry))
            complete = complete and entry["status"] == "present" and entry["store"]["returncode"] == 0
            receipt["files"].append(entry)
        receipt["retention_status"] = "complete" if complete else "incomplete"
        receipt_path = dest / "receipt.json"
        write_new_json(receipt_path, receipt)
        outcome = CHECKPOINT.put(os.environ.get("RT_STORE"), receipt_path, f"{prefix}/receipt.json", command_prefix=STORE_BOUND)
        write_new_json(dest / "receipt-store.json", {"object": f"{prefix}/receipt.json",
                                                    "sha256": CHECKPOINT.digest(receipt_path), **outcome})
        complete = complete and outcome["returncode"] == 0
        self.failed = self.failed or not complete
        with (self.output / "checkpoints.tsv").open("a") as stream:
            stream.write(f"{self.phase}\t{event}\t{int(not complete)}\t{now()}\t{prefix}/receipt.json\n")
        if not complete:
            failure = self.output / "durability.exit"
            if not failure.exists():
                with failure.open("x") as stream:
                    stream.write("1\n")
        print(f"checkpoint {self.phase} {event}: {'complete' if complete else 'incomplete'}; "
              f"raw exit {raw_exit}; receipt put exit {outcome['returncode']}", file=sys.stderr, flush=True)
        self.previous = observed
        return complete

    def interrupted(self, reason):
        cleanup = cleanup_group(self.pgid, self.session)
        self.capture("interrupted", cleanup={"reason": reason, **cleanup})
        return 1

    def failed_retention(self, error):
        self.failed = True
        if self.interruption:
            cleanup_group(self.pgid, self.session)
        for path, text in (
            (self.output / "durability.exit", "1\n"),
            (self.output / "checkpoints.tsv", f"{self.phase}\terror\t1\t{now()}\t\n"),
        ):
            try:
                with path.open("a") as stream:
                    stream.write(text)
            except OSError:
                pass
        try:
            write_new_json(self.output / f"{self.phase}-retention-error.json", {
                "phase_status": "incomplete", "raw_exit": None, "verdict": "no-verdict",
                "retention_status": "incomplete", "error": str(error),
            })
        except OSError:
            pass

    def watch(self, interval):
        def stopped(signum, _frame):
            self.interruption = signal.Signals(signum).name
        for sig in (signal.SIGHUP, signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, stopped)
        self.capture("start")
        if self.interruption:
            return self.interrupted(self.interruption)
        print("READY", flush=True)
        selector = selectors.DefaultSelector()
        selector.register(sys.stdin, selectors.EVENT_READ)
        pending = b""
        next_snapshot = time.monotonic() + interval
        try:
            while True:
                if self.interruption:
                    return self.interrupted(self.interruption)
                if selector.select(min(0.2, max(0, next_snapshot - time.monotonic()))):
                    data = os.read(sys.stdin.fileno(), 4096)
                    if not data:
                        return self.interrupted("driver pipe closed before completion")
                    pending += data
                    while b"\n" in pending:
                        line, pending = pending.split(b"\n", 1)
                        fields = line.decode("ascii").split()
                        if len(fields) == 2 and fields[0] == "running":
                            pgid = int(fields[1])
                            if self.command_pid is not None:
                                raise ValueError("command process group was already registered")
                            if os.getppid() != self.owner:
                                raise ValueError("command owner exited before registration")
                            session = owned_group(pgid, self.owner)
                            if session is None or process_identity(pgid) != (self.owner, pgid, session):
                                raise ValueError("registration requires a live owned group leader")
                            self.session = session
                            self.command_pid = self.pgid = pgid
                            if os.getppid() != self.owner:
                                raise ValueError("command owner exited before acknowledgement")
                            print(f"OWNED {pgid}", flush=True)
                        elif len(fields) == 2 and fields[0] == "complete":
                            if self.command_pid is None:
                                raise ValueError("command completed before ownership registration")
                            raw = int(fields[1])
                            if not 0 <= raw <= 255:
                                raise ValueError("command exit is outside the shell exit range")
                            complete = self.capture("complete", raw_exit=raw)
                            print("DONE", flush=True)
                            return int(self.failed)
                        elif fields == ["interrupted"]:
                            return self.interrupted("driver interrupted before observing completion")
                        else:
                            raise ValueError("invalid phase lifecycle message")
                if time.monotonic() >= next_snapshot:
                    if self.changed() != self.previous:
                        self.capture("progress")
                    next_snapshot = time.monotonic() + interval
        finally:
            selector.close()


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    identify = commands.add_parser("identity")
    for argument in ("head", "tree", "names", "controls", "output"):
        identify.add_argument(argument)
    watch = commands.add_parser("watch")
    watch.add_argument("--interval", type=float, default=60)
    for argument in ("identity", "output", "phase"):
        watch.add_argument(argument)
    stop = commands.add_parser("stop")
    stop.add_argument("pgid", type=int)
    stop.add_argument("owner", type=int)
    args = parser.parse_args()
    phase = None
    try:
        if args.command == "identity":
            return identity(args)
        if args.command == "stop":
            session = owned_group(args.pgid, args.owner)
            result = cleanup_group(args.pgid, session)
            try:
                print(json.dumps(result, sort_keys=True), file=sys.stderr, flush=True)
            except OSError:
                pass
            return int(not result["observation_complete"] or bool(result["live_processes"]))
        if args.interval <= 0:
            parser.error("interval must be positive")
        phase = Phase(args)
        return phase.watch(args.interval)
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        if phase is not None:
            phase.failed_retention(error)
        print(f"checkpoint incomplete: {error}", file=sys.stderr, flush=True)
        return 1


if __name__ == "__main__":
    sys.exit(main())
