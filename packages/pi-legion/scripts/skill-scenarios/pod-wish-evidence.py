"""Ship only credential-scanned outputs through the replay Job's protected logs."""
import base64
from contextlib import contextmanager
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tarfile
import tempfile

MAX_TAR = 4 * 1024 * 1024
FRAME = 9 * 1024
SCORED_FILES = ("score.json", "world.json", "system-prompt.md")
EXTRA_FILES = (
    "pod-calls.jsonl", "calls.jsonl", "out.txt", "model.txt", "pod-reason-source.json",
    "judgment.json",
)
CASE_FILES = ("rebuilt-from.json", "dispatch-reads.jsonl", "dispatch-writes.jsonl")
RIG_LINK = re.compile(r"\.\./\.\./runs/([0-9a-f]{16})")


@contextmanager
def directory(path, parent=None):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
    try:
        yield fd
    finally:
        os.close(fd)


@contextmanager
def mapped_run(work, mapped, name):
    # Restored archives contain directories. The rig uses relative map links instead.
    if stat.S_ISLNK(os.stat(name, dir_fd=mapped, follow_symlinks=False).st_mode):
        target = RIG_LINK.fullmatch(os.readlink(name, dir_fd=mapped))
        if target is None:
            raise ValueError("the run map link is not in the rig's layout")
        # Read the link text, then open its expected target without traversing any links.
        with directory("runs", work) as runs, directory(target[1], runs) as run:
            yield run
    else:
        with directory(name, mapped) as run:
            yield run


def session_files(parent, prefix):
    for name in sorted(os.listdir(parent)):
        member = f"{prefix}/{name}"
        if stat.S_ISDIR(os.stat(name, dir_fd=parent, follow_symlinks=False).st_mode):
            with directory(name, parent) as child:
                yield from session_files(child, member)
        elif name.endswith(".jsonl"):
            yield parent, name, member


def add_scanned(tape, parent, source, name, legion, key, *, read_outcome=False):
    if key in os.fsencode(name):
        raise ValueError("the replay evidence contains the model credential")

    def open_source(path, flags):
        return os.open(path, flags | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)

    # The scanner and tar must read the same bytes even if a run writer changes the source.
    with open(source, "rb", opener=open_source) as original, tempfile.TemporaryFile() as body:
        if not stat.S_ISREG(os.fstat(original.fileno()).st_mode):
            raise ValueError("the replay evidence contains a non-regular file")
        carry = b""
        while chunk := original.read(65536):
            contents = carry + chunk
            if key in contents:
                raise ValueError("the replay evidence contains the model credential")
            carry = contents[1 - len(key):] if len(key) > 1 else b""
            body.write(chunk)
        size = body.tell()
        body.seek(0)
        scan = subprocess.run(
            [legion, "leak-check", "credentials", "pod replay evidence"], stdin=body,
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False,
        )
        if scan.returncode != 0:
            raise ValueError("the replay evidence credential scan did not clear")
        body.seek(0)
        tarinfo = tarfile.TarInfo(name)
        tarinfo.size = size
        tarinfo.mode = 0o600
        tape.addfile(tarinfo, body)
        if read_outcome:
            body.seek(0)
            row = json.load(body)
            if not isinstance(row, dict) or row.get("outcome") not in ("scored", "rig-error"):
                raise ValueError("the replay evidence contains an invalid score row")
            return row["outcome"]


def add_run(tape, run, prefix, legion, key):
    scored = add_scanned(
        tape, run, "row.json", f"{prefix}/row.json", legion, key, read_outcome=True
    ) == "scored"
    present = set(os.listdir(run))
    for name in (*SCORED_FILES, *EXTRA_FILES):
        if name in present or (scored and name in SCORED_FILES):
            add_scanned(tape, run, name, f"{prefix}/{name}", legion, key)
    if scored or "case" in present:
        with directory("case", run) as case:
            present_case = set(os.listdir(case))
            for name in CASE_FILES:
                if name in present_case or (scored and name == "rebuilt-from.json"):
                    add_scanned(tape, case, name, f"{prefix}/case/{name}", legion, key)
    if "sessions" in present:
        with directory("sessions", run) as sessions:
            for parent, source, name in session_files(sessions, f"{prefix}/sessions"):
                add_scanned(tape, parent, source, name, legion, key)


def add_evidence(tape, root, legion, key):
    with directory(root) as work, directory("maps", work) as maps:
        with directory("runs", maps) as mapped:
            names = sorted(name for name in os.listdir(mapped) if name.startswith("pod-wish-cases-"))
            if not names:
                raise ValueError("the replay produced no score rows")
            with directory("built-from", maps) as built:
                for name in names:
                    add_scanned(tape, built, name, f"maps/built-from/{name}", legion, key)
                    with mapped_run(work, mapped, name) as run:
                        add_run(tape, run, f"maps/runs/{name}", legion, key)
        add_scanned(tape, work, "isolation.json", "isolation.json", legion, key)


def emit(root, token_file):
    key = token_file.read_bytes().strip()
    if not key:
        raise ValueError("the model token is empty")
    legion = os.environ.get("SKILL_REBUILD_LEGION", "legion")
    with tempfile.TemporaryFile() as bundle:
        with gzip.GzipFile(fileobj=bundle, mode="wb", mtime=0) as zipped:
            with tarfile.open(fileobj=zipped, mode="w|") as tape:
                add_evidence(tape, root, legion, key)
        if bundle.tell() > MAX_TAR:
            raise ValueError("the compressed evidence exceeds the private log limit")
        bundle.seek(0)
        digest = hashlib.sha256()
        index = 0
        while chunk := bundle.read(FRAME):
            print(f"POD_WISH_EVIDENCE {index} {base64.b64encode(chunk).decode('ascii')}")
            digest.update(chunk)
            index += 1
        print(f"POD_WISH_EVIDENCE_END {index} {digest.hexdigest()}")


if __name__ == "__main__":
    try:
        if len(sys.argv) != 3:
            raise ValueError("usage: pod-wish-evidence.py <run store> <model token file>")
        emit(sys.argv[1], Path(sys.argv[2]))
    except (ValueError, OSError) as error:
        print(f"pod-wish-evidence: {type(error).__name__}", file=sys.stderr)
        sys.exit(1)
