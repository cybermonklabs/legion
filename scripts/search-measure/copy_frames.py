"""Write and read the copy Job's CRF1 log.

The Job harness gives FrameWriter a text stream reserved for frames. It calls
write(record) for dictionaries with a nonempty `kind`, and error(message, **fields)
for failures. start_heartbeat(writer) returns a stop function that joins the thread.
Stop it before calling writer.end() on every exit. END seals the stream, including
when the last record is an error. A caller must inspect error records itself.

The CLI calls follow(namespace, job, container, raw_log_path, logging_project)
with a Job name, the container `copy-run`, and a fresh or empty file under $TMPDIR.
An optional job_finished callback checks the manager if no pod has appeared, and
an optional job_failure callback gives the Job's own failure reason, such as
DeadlineExceeded, which the Job controller writes on the Job and not on the pod.
Follow reads no pod and no Cloud Logging page until an optional job_placed
callback returns True. An optional worker_cluster narrows the Cloud Logging
filter to that worker.
Follow saves validated frames without timestamps or repeats and returns the decoded
records. check_log(path) validates an existing raw log and returns the same records.
read_frames(lines) validates any text line iterator. FrameError identifies a log
refusal by line number. FollowError identifies a pod or transport failure.

Checksums hash the ASCII base64 payload, not the compressed bytes. A `chunk` is
reserved for transport: `index` starts at zero, `count` is the total parts, and
`data` is a base64 slice of the original record's gzip stream.
"""

import base64
import gzip
import hashlib
import json
import os
import re
import subprocess
import threading
import time
import zlib
from contextlib import closing
from datetime import datetime, timedelta, timezone
from functools import partial

from dispatch_read import require_under_tmpdir

MAX_LINE_BYTES = 8_000
# Even if gzip does not shrink a chunk record, both base64 layers fit at this size.
_CHUNK_BYTES = 4_000
_HEARTBEAT_SECONDS = 300
_FRAME = re.compile(r"CRF1 ([1-9][0-9]{0,19}) ([0-9a-f]{16}) ([A-Za-z0-9+/]+={0,2})")
_END = re.compile(r"CRF1 END (0|[1-9][0-9]{0,19}) ([0-9a-f]{64})")
_TIMESTAMP = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}"
                        r"(?:\.[0-9]{1,9})?(?:Z|[+-][0-9]{2}:[0-9]{2})")
_JOB_LABEL = "batch.kubernetes.io/job-name="
_METADATA_URL = "http://metadata.google.internal/computeMetadata/v1/instance/"
_LOGGING_URL = "https://logging.googleapis.com/v2/entries:list"


class FrameError(ValueError):
    def __init__(self, line_number, message):
        self.line_number = line_number
        super().__init__(f"line {line_number}: {message}")


class NotFrameError(FrameError):
    """Not a CRF1 line or not a gzipped JSON record with a kind."""


class ChecksumError(FrameError):
    """Frame payload does not match its checksum."""


class SequenceGapError(FrameError):
    """A frame's sequence number is higher than expected."""


class RepeatedSequenceError(FrameError):
    """The sequence number already appeared in the log."""


class MissingEndError(FrameError):
    """The log ended before END."""


class EndCountError(FrameError):
    """The END count does not match the frame count."""


class EndDigestError(FrameError):
    """The END digest does not match the frame checksums."""


class IncompleteChunksError(FrameError):
    """A chunk set is invalid or is missing one or more parts."""


class FollowError(RuntimeError):
    """The pod or a log read failed."""


def _utc_now():
    return datetime.now(timezone.utc)


def _b64(data):
    return base64.b64encode(data).decode("ascii")


def pack(record):
    return gzip.compress(json.dumps(record, separators=(",", ":")).encode(), mtime=0)


def _unpack(data):
    record = json.loads(gzip.decompress(data))
    if not _has_kind(record):
        raise ValueError("record needs a kind")
    return record


def _has_kind(record):
    return isinstance(record, dict) and isinstance(record.get("kind"), str) and bool(record["kind"])


def _checksum(payload):
    return hashlib.sha256(payload.encode("ascii")).hexdigest()[:16]


class FrameWriter:
    def __init__(self, stream, *, now=_utc_now):
        self._stream = stream
        self._now = now
        self._lock = threading.Lock()
        self._count = 0
        self._digest = hashlib.sha256()
        self._ended = False

    def write(self, record: dict):
        if not _has_kind(record) or record["kind"] == "chunk":
            raise ValueError("record needs a nonempty kind other than chunk")
        packed = pack(record)
        with self._lock:
            if self._ended:
                raise ValueError("cannot write after END")
            # CRF1, three spaces, 16 hex characters, the sequence, and the newline.
            if 25 + len(str(self._count + 1)) + 4 * ((len(packed) + 2) // 3) <= MAX_LINE_BYTES:
                self._write_frame(packed)
                return
            count = (len(packed) + _CHUNK_BYTES - 1) // _CHUNK_BYTES
            for index, start in enumerate(range(0, len(packed), _CHUNK_BYTES)):
                self._write_frame(pack({"kind": "chunk", "index": index, "count": count,
                                        "data": _b64(packed[start:start + _CHUNK_BYTES])}))

    def _write_frame(self, packed):
        payload = _b64(packed)
        checksum = _checksum(payload)
        line = f"CRF1 {self._count + 1} {checksum} {payload}\n"
        if len(line) > MAX_LINE_BYTES:
            raise ValueError("frame exceeds 8000 bytes")
        self._stream.write(line)
        self._stream.flush()
        self._count += 1
        self._digest.update(checksum.encode("ascii"))

    def heartbeat(self):
        self.write({"kind": "heartbeat", "at": self._now().isoformat()})

    def error(self, message, **fields):
        self.write({**fields, "kind": "error", "message": message})

    def end(self):
        with self._lock:
            if not self._ended:
                self._stream.write(f"CRF1 END {self._count} {self._digest.hexdigest()}\n")
                self._stream.flush()
                self._ended = True


def start_heartbeat(writer, *, event=None):
    """Start a heartbeat every 300 seconds. Call the returned function to stop it."""
    stopped = threading.Event() if event is None else event

    def beat():
        while not stopped.wait(_HEARTBEAT_SECONDS):
            writer.heartbeat()

    thread = threading.Thread(target=beat, daemon=True)
    thread.start()

    def stop():
        stopped.set()
        thread.join()

    return stop


_DECODE_ERRORS = (ValueError, EOFError, OSError, zlib.error, RecursionError)


class _FrameReader:
    """Validate the raw log as it grows. Only the follower can accept replayed frames."""

    def __init__(self):
        self.checksums = []
        self.digest = hashlib.sha256()
        self.records = []
        self.ended = False
        self.parts = []
        self.part_count = 0

    def add(self, line, number, *, replay=False):
        if self.ended or len(line) + 1 > MAX_LINE_BYTES:
            raise NotFrameError(number, "expected a CRF1 frame")
        end = _END.fullmatch(line)
        if end:
            count, digest = end.groups()
            if int(count) != len(self.checksums):
                raise EndCountError(number, "END count does not match the frame count")
            if digest != self.digest.hexdigest():
                raise EndDigestError(number, "END digest does not match the frame checksums")
            if self.parts:
                raise IncompleteChunksError(number, "END before the last chunk")
            self.ended = True
            return True

        frame = _FRAME.fullmatch(line)
        if not frame:
            raise NotFrameError(number, "expected a CRF1 frame")
        seq, checksum, payload = frame.groups()
        seq = int(seq)
        if _checksum(payload) != checksum:
            raise ChecksumError(number, "frame checksum does not match")
        expected = len(self.checksums) + 1
        if seq < expected:
            if replay and self.checksums[seq - 1] == checksum:
                return False
            raise RepeatedSequenceError(number, "frame repeats a sequence number")
        if seq > expected:
            raise SequenceGapError(number, f"sequence gap: expected frame {expected}")

        try:
            record = _unpack(base64.b64decode(payload, validate=True))
        except _DECODE_ERRORS:
            raise NotFrameError(number, "expected a gzipped JSON record with a kind") from None
        if record["kind"] == "chunk":
            self._add_chunk(record, number)
        elif self.parts:
            raise IncompleteChunksError(number, "record before the last chunk")
        else:
            self.records.append(record)
        self.checksums.append(checksum)
        self.digest.update(checksum.encode("ascii"))
        return True

    def _add_chunk(self, record, number):
        index, count, data = (record.get(key) for key in ("index", "count", "data"))
        if (type(index) is not int or type(count) is not int or count < 2
                or index != len(self.parts) or index >= count
                or (self.parts and count != self.part_count) or not isinstance(data, str) or not data):
            raise IncompleteChunksError(number, "invalid chunk index, count, or data")
        self.part_count = count
        try:
            self.parts.append(base64.b64decode(data, validate=True))
            if len(self.parts) == count:
                record = _unpack(b"".join(self.parts))
                if record["kind"] == "chunk":
                    raise ValueError("nested chunk set")
                self.records.append(record)
                self.parts.clear()
        except _DECODE_ERRORS:
            raise IncompleteChunksError(number, "invalid chunk data") from None


def read_frames(lines):
    """Return the ordered records from newline-terminated or split text lines."""
    reader = _FrameReader()
    number = 0
    trailing_empty = False
    for number, line in enumerate(lines, 1):
        if trailing_empty:
            raise NotFrameError(number - 1, "blank line inside the log")
        if line == "":  # split("\n") can leave one empty item after the last newline.
            trailing_empty = True
            continue
        reader.add(line.removesuffix("\n"), number)
    if not reader.ended:
        raise MissingEndError(number if trailing_empty else number + 1, "missing END")
    return reader.records


def check_log(path):
    with open(path, encoding="utf-8", errors="replace", newline="\n") as stream:
        return read_frames(stream)


def _run_json(run, args, description, *, input=None, allow_empty=False, timeout=65):
    try:
        result = run(args, capture_output=True, text=True, errors="replace", input=input,
                     timeout=timeout)
        if result.returncode == 0:
            if allow_empty and not result.stdout.strip():
                return None
            answer = json.loads(result.stdout)
            if isinstance(answer, dict) and "error" not in answer:
                return answer
    except (OSError, subprocess.TimeoutExpired, ValueError):
        pass
    raise FollowError(f"could not read {description}")


def metadata_curl(path):
    """Return the curl argv that reads this instance's metadata value at path."""
    return ["curl", "--disable", "--silent", "--fail", "--max-time", "5", "--noproxy", "*",
            "-H", "Metadata-Flavor: Google", _METADATA_URL + path]


def _logging_page(request, *, run):
    metadata = _run_json(run, metadata_curl("service-accounts/default/token"), "metadata access token", timeout=10)
    token = metadata.get("access_token")
    if not isinstance(token, str) or not re.fullmatch(r"[A-Za-z0-9._~+/-]+=*", token):
        raise FollowError("invalid metadata access token")
    # Only stdin holds the bearer header. The request body contains no credential.
    return _run_json(
        run, ["curl", "--disable", "--silent", "--fail", "--max-time", "60", "-H", "@-",
              "-H", "Content-Type: application/json", "--data-binary", json.dumps(request),
              _LOGGING_URL], "Cloud Logging entries", input=f"Authorization: Bearer {token}\n")


def _logging_entries(page, project, query, order, page_size):
    request = {"resourceNames": [f"projects/{project}"], "filter": query,
               "orderBy": order, "pageSize": page_size}
    while True:
        answer = page(dict(request))
        if "error" in answer:
            raise FollowError("could not read Cloud Logging entries")
        yield from answer.get("entries", [])
        token = answer.get("nextPageToken")
        if not token:
            return
        request["pageToken"] = token


def _cloud_lines(page, project, namespace, job, pod, container, now, *, cluster):
    oldest = (now() - timedelta(days=30)).strftime("%Y-%m-%dT%H:%M:%SZ")
    query = (f'resource.type="k8s_container" resource.labels.namespace_name={json.dumps(namespace)} '
             f'labels."k8s-pod/job-name"={json.dumps(job)} '
             f'resource.labels.container_name={json.dumps(container)} timestamp>="{oldest}"')
    if cluster is not None:
        query += f" resource.labels.cluster_name={json.dumps(cluster)}"
    if pod is None:
        entry = next(_logging_entries(page, project, query, "timestamp desc", 1), {})
        pod = entry.get("resource", {}).get("labels", {}).get("pod_name")
        if not pod:
            return
    query += f" resource.labels.pod_name={json.dumps(pod)}"
    for entry in _logging_entries(page, project, query, "timestamp asc", 1000):
        text = entry.get("textPayload")
        if not isinstance(text, str):
            text = json.dumps(entry.get("jsonPayload"), separators=(",", ":"))
        yield text.removesuffix("\n")


def _container_state(pod, container):
    for status in pod.get("status", {}).get("containerStatuses", []):
        if status.get("name") == container:
            return status.get("state", {})
    return {}


def _live_lines(popen, args):
    try:
        with popen(args, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True,
                   errors="replace") as process:
            try:
                yield from process.stdout
            finally:
                if process.poll() is None:
                    process.kill()
    except OSError:
        raise FollowError("could not read kubectl logs") from None


def _open_private(path, flags):
    return os.open(path, flags, 0o600)


def follow(namespace, job, container, raw_log_path, logging_project, *,
           run=subprocess.run, popen=subprocess.Popen, sleep=time.sleep, now=_utc_now,
           logging_page=None, job_finished=None, job_failure=None, job_placed=None, worker_cluster=None):
    """Follow one pod, resume at the last timestamp, and validate any Cloud Logging tail."""
    label = _JOB_LABEL + job
    reader = _FrameReader()
    cmd = ["kubectl", "-n", namespace]
    page = partial(_logging_page, run=run) if logging_page is None else logging_page
    path = require_under_tmpdir(raw_log_path)
    with open(path, "a", encoding="ascii", opener=_open_private) as raw_log:
        if raw_log.tell():
            raise FollowError("raw log is not empty")

        def save(line, *, replay):
            if reader.add(line, len(reader.checksums) + 1, replay=replay):
                raw_log.write(line + "\n")
                raw_log.flush()

        pod_name = None
        while pod_name is None:
            placed = job_placed is None or job_placed()
            if placed:
                pods = _run_json(run, cmd + ["get", "pods", "-l", label,
                                            "--sort-by=.metadata.creationTimestamp", "-o", "json"],
                                 "Job pods")["items"]
                if pods:
                    pod = pods[-1]
                    pod_name = pod["metadata"]["name"]
                    break
            if job_finished is not None and job_finished():
                break
            sleep(1)

        last_timestamp = None
        followed = False
        while pod_name is not None and pod is not None:
            status = pod.get("status", {})
            state = _container_state(pod, container)
            terminated = state.get("terminated")
            failed = status.get("phase") == "Failed" or (terminated and terminated.get("exitCode"))
            if failed and (followed or terminated is None):
                reason = status.get("reason") or (terminated or {}).get("reason") or "Failed"
                if (terminated or {}).get("exitCode") is not None:
                    reason += f" (exit {terminated['exitCode']})"
                # A Job past its deadline is ended by the Job controller, which records
                # DeadlineExceeded on the Job alone: its pod reads Error, exit 143.
                if job_failure is not None and (job_reason := job_failure()):
                    reason += f"; the Job: {job_reason}"
                # The command deletes the Job, and its pod with it, so keep the pod's status for a
                # reader: it holds the reason and the exit codes. The spec stays out of the file.
                status_path = f"{path}.pod-status.json"
                with open(status_path, "w", encoding="utf-8", opener=_open_private) as saved:
                    json.dump({"name": pod_name, "status": status}, saved)
                raise FollowError(f"pod {pod_name} ended without END: {reason}; its status is in {status_path}")
            if followed and (terminated is not None or status.get("phase") == "Succeeded"):
                raise MissingEndError(len(reader.checksums) + 1, "pod ended without END")
            if "running" in state or terminated is not None or status.get("phase") == "Succeeded":
                args = cmd + ["logs", "-f", "--timestamps", "-c", container, f"pod/{pod_name}"]
                if last_timestamp is not None:
                    args.append(f"--since-time={last_timestamp}")
                # Closing the iterator stops kubectl even if it has not closed stdout after END.
                with closing(_live_lines(popen, args)) as lines:
                    for line in lines:
                        timestamp, sep, frame = line.removesuffix("\n").partition(" ")
                        if not sep or not _TIMESTAMP.fullmatch(timestamp):
                            raise NotFrameError(len(reader.checksums) + 1, "expected a log timestamp")
                        save(frame, replay=followed)
                        if reader.ended:
                            return reader.records
                        last_timestamp = timestamp
                followed = True
            else:
                sleep(1)
            pod = _run_json(run, cmd + ["get", "pod", pod_name, "-o", "json", "--ignore-not-found"],
                            "pod status", allow_empty=True)

        if placed:
            for line in _cloud_lines(page, logging_project, namespace, job, pod_name, container, now,
                                     cluster=worker_cluster):
                save(line, replay=True)
                if reader.ended:
                    return reader.records
            message = "missing END after Cloud Logging read"
        else:
            message = "missing END: Job finished before worker placement"
        # The Job controller deletes the pod of a Job past its deadline, so the pod can be gone
        # before a read of its status: the Job's own reason is then the one left to name.
        if job_failure is not None and (job_reason := job_failure()):
            message += f"; the Job: {job_reason}"
        raise MissingEndError(len(reader.checksums) + 1, message)
