"""Test copy Job frames and log following without sleep or a cluster."""

import base64
import gzip
import hashlib
import io
import json
import os
import random
import subprocess
import tempfile
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

from copy_frames import (
    ChecksumError,
    EndCountError,
    EndDigestError,
    FollowError,
    FrameWriter,
    IncompleteChunksError,
    MissingEndError,
    NotFrameError,
    RepeatedSequenceError,
    SequenceGapError,
    check_log,
    follow,
    read_frames,
    start_heartbeat,
)


NOW = datetime(2026, 1, 31, 0, 0, tzinfo=timezone.utc)
TIMESTAMPS = [f"2026-01-31T00:00:00.00000000{i}Z" for i in range(4)]
RECORDS = [{"kind": "result", "value": n} for n in range(3)]


def encode(*records):
    # Generate frames for the follower's state tests. A separate test reads the captured log.
    stream = io.StringIO()
    writer = FrameWriter(stream)
    for record in records:
        writer.write(record)
    writer.end()
    return stream.getvalue().splitlines(keepends=True)


def large_record():
    rng = random.Random(1)
    alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
    return {"kind": "result", "value": "".join(rng.choices(alphabet, k=100_000))}


def seal(frames):
    checksums = "".join(line.split()[2] for line in frames).encode("ascii")
    return f"CRF1 END {len(frames)} {hashlib.sha256(checksums).hexdigest()}\n"


def corrupt_checksum(line):
    prefix, seq, checksum, payload = line.split(" ")
    bad = ("1" if checksum[0] == "0" else "0") + checksum[1:]
    return f"{prefix} {seq} {bad} {payload}"


class FrameTest(unittest.TestCase):
    def test_round_trip_and_wire_format(self):
        sample = [{"kind": "result", "name": "✉\nsecond line"}, {"kind": "meta", "x": None}]
        lines = encode(*sample)
        self.assertEqual(read_frames(iter(lines)), sample)
        for i, (line, record) in enumerate(zip(lines[:-1], sample), 1):
            prefix, seq, checksum, payload = line.removesuffix("\n").split(" ")
            self.assertEqual((prefix, seq), ("CRF1", str(i)))
            self.assertEqual(checksum, hashlib.sha256(payload.encode("ascii")).hexdigest()[:16])
            self.assertEqual(json.loads(gzip.decompress(base64.b64decode(payload))), record)
        self.assertEqual(lines[-1], seal(lines[:-1]))

    def test_a_100000_character_record_is_chunked_and_rejoined(self):
        large = large_record()
        records = [RECORDS[0], large, large, RECORDS[1]]
        lines = encode(*records)
        self.assertGreater(len(lines), len(records) + 1)
        self.assertTrue(all(len(line.encode("ascii")) <= 8_000 for line in lines))
        self.assertEqual(read_frames(iter(lines)), records)

    def test_concurrent_writes_keep_chunk_sets_together(self):
        large = large_record()
        records = [dict(large, n=i) if i % 2 else {"kind": "result", "n": i} for i in range(8)]
        stream = io.StringIO()
        writer = FrameWriter(stream)
        with ThreadPoolExecutor(max_workers=4) as pool:
            list(pool.map(writer.write, records))
        writer.end()
        self.assertCountEqual(read_frames(stream.getvalue().splitlines()), records)

    def test_heartbeat_error_and_idempotent_end(self):
        class BeatOnce:
            def __init__(self):
                self.calls = []
                self.stopped = False
                self.daemon = None

            def wait(self, seconds):
                self.calls.append(seconds)
                self.daemon = threading.current_thread().daemon
                return len(self.calls) > 1

            def set(self):
                self.stopped = True

        stream = io.StringIO()
        writer = FrameWriter(stream, now=lambda: NOW)
        event = BeatOnce()
        stop = start_heartbeat(writer, event=event)
        stop()
        self.assertEqual(event.calls, [300, 300])
        self.assertTrue(event.daemon)
        self.assertTrue(event.stopped)
        writer.error("test failure", step="score", kind="not-error")
        writer.end()
        before = stream.getvalue()
        writer.end()
        self.assertEqual(stream.getvalue(), before)
        self.assertEqual(read_frames(before.split("\n")), [
            {"kind": "heartbeat", "at": NOW.isoformat()},
            {"kind": "error", "message": "test failure", "step": "score"},
        ])
        with self.assertRaisesRegex(ValueError, "after END"):
            writer.write(RECORDS[0])

    def test_nonframe_refusal_names_number_but_not_text(self):
        lines = encode(*RECORDS)
        lines[1] = "confidential diagnostics\n"
        with self.assertRaises(NotFrameError) as caught:
            read_frames(lines)
        self.assertEqual(caught.exception.line_number, 2)
        self.assertIn("line 2:", str(caught.exception))
        self.assertNotIn("confidential diagnostics", str(caught.exception))

    def test_only_the_trailing_newline_can_leave_an_empty_item(self):
        lines = encode(RECORDS[0])
        self.assertEqual(read_frames("".join(lines).split("\n")), RECORDS[:1])
        for extra in ("", "\n"):
            with self.subTest(extra=extra), self.assertRaisesRegex(NotFrameError, "line 2:"):
                read_frames([lines[0], extra, lines[1]])
        with self.assertRaisesRegex(NotFrameError, "line 3:"):
            read_frames(lines + ["\n"])

    def test_refuses_wrong_checksum(self):
        lines = encode(*RECORDS)
        lines[1] = corrupt_checksum(lines[1])
        with self.assertRaisesRegex(ChecksumError, "line 2:"):
            read_frames(lines)

    def test_refuses_a_sequence_gap(self):
        lines = encode(*RECORDS)
        del lines[1]
        with self.assertRaisesRegex(SequenceGapError, "line 2:"):
            read_frames(lines)

    def test_refuses_a_repeated_sequence(self):
        lines = encode(*RECORDS)
        lines.insert(1, lines[0])
        with self.assertRaisesRegex(RepeatedSequenceError, "line 2:"):
            read_frames(lines)

    def test_refuses_missing_end(self):
        with self.assertRaisesRegex(MissingEndError, "line 4:"):
            read_frames(encode(*RECORDS)[:-1])

    def test_refuses_wrong_end_count(self):
        lines = encode(*RECORDS)
        lines[-1] = lines[-1].replace("END 3 ", "END 4 ")
        with self.assertRaisesRegex(EndCountError, "line 4:"):
            read_frames(lines)

    def test_refuses_wrong_end_digest(self):
        lines = encode(*RECORDS)
        lines[-1] = "CRF1 END 3 " + "0" * 64 + "\n"
        with self.assertRaisesRegex(EndDigestError, "line 4:"):
            read_frames(lines)

    def test_refuses_incomplete_chunks_even_with_a_valid_end(self):
        frames = encode(large_record())[:1]
        with self.assertRaisesRegex(IncompleteChunksError, "line 2:"):
            read_frames(frames + [seal(frames)])

    def test_refuses_data_after_end(self):
        lines = encode(RECORDS[0])
        with self.assertRaisesRegex(NotFrameError, "line 3:"):
            read_frames(lines + lines[:1])

    def test_check_log_refuses_the_copy_run_negative_controls(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "saved.log"
            lines = encode(*RECORDS)
            path.write_text("".join(lines), encoding="ascii")
            self.assertEqual(check_log(path), RECORDS)
            path.write_text("".join(lines[:1] + lines[2:]), encoding="ascii")
            with self.assertRaisesRegex(SequenceGapError, "line 2:"):
                check_log(path)
            path.write_text("".join([lines[0], corrupt_checksum(lines[1]), *lines[2:]]), encoding="ascii")
            with self.assertRaisesRegex(ChecksumError, "line 2:"):
                check_log(path)

    def test_the_probe_jobs_log_through_the_kubelet_reads_whole(self):
        # The kubelet log of a probe Job under gVisor contains a record split into chunks.
        records = check_log(TESTDATA / "copy_frames_probe.txt")
        self.assertEqual([record["kind"] for record in records], [
            "start", "versions", "resources", "probe_chunk", "resources", "probe_env", "resources",
            "probe_metadata", "resources"])
        chunk = next(record for record in records if record["kind"] == "probe_chunk")
        self.assertEqual(len(base64.b64decode(chunk["data"])), 50_000)
        # One environment variable of 100,000 characters reached a child whole.
        self.assertIn({"kind": "probe_env", "sent_length": 100_000, "read_length": 100_000, "whole": True},
                      records)


TESTDATA = Path(__file__).resolve().parent / "testdata"


POD_NAME = "example-job-abcd"
LABEL = "batch.kubernetes.io/job-name=example-job"
CONTAINER = "copy-run"
POD = {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": POD_NAME},
       "status": {"phase": "Running", "containerStatuses": [
           {"name": CONTAINER, "state": {"running": {"startedAt": TIMESTAMPS[0]}}},
       ]}}


def completed(args, payload):
    return subprocess.CompletedProcess(args, 0, "" if payload is None else json.dumps(payload), "")


def log_entry(index, line):
    # Use a stand-in entry for the state tests. A separate test reads the captured page.
    return {"timestamp": TIMESTAMPS[index], "textPayload": line.removesuffix("\n"),
            "resource": {"type": "k8s_container", "labels": {
                "namespace_name": "example-ns", "pod_name": POD_NAME, "container_name": CONTAINER,
            }}}


class LogProcess:
    def __init__(self, lines):
        self.stdout = iter(lines)
        self.killed = False

    def __enter__(self):
        return self

    def __exit__(self, *args):
        pass

    def poll(self):
        return None

    def kill(self):
        self.killed = True


class FollowTest(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(tempfile.TemporaryDirectory())
        self.enterContext(patch.dict(os.environ, {"TMPDIR": directory}))
        self.path = Path(directory) / "raw.log"
        self.frames = encode(*RECORDS)
        self.live = [f"{ts} {line}" for ts, line in zip(TIMESTAMPS, self.frames)]
        self.pod_lists = [[POD]]
        self.states = []
        self.streams = []
        self.log_commands = []
        self.processes = []
        self.pages = []
        self.requests = []
        self.sleeps = []

    def kubectl(self, args, **_kwargs):
        self.assertEqual(args[:3], ["kubectl", "-n", "example-ns"])
        if args[3:5] == ["get", "pods"]:
            self.assertEqual(args[5:], ["-l", LABEL, "--sort-by=.metadata.creationTimestamp", "-o", "json"])
            return completed(args, {"apiVersion": "v1", "kind": "PodList", "items": self.pod_lists.pop(0)})
        self.assertEqual(args[3:], ["get", "pod", POD_NAME, "-o", "json", "--ignore-not-found"])
        return completed(args, self.states.pop(0))

    def popen(self, args, **_kwargs):
        self.log_commands.append(args)
        self.assertEqual(args[:9], ["kubectl", "-n", "example-ns", "logs", "-f", "--timestamps",
                                    "-c", CONTAINER, f"pod/{POD_NAME}"])
        process = LogProcess(self.streams.pop(0))
        self.processes.append(process)
        return process

    def cloud(self, request):
        self.requests.append(request)
        return self.pages.pop(0)

    def follow(self, **options):
        options = {"run": self.kubectl, "popen": self.popen, "logging_page": self.cloud,
                   "sleep": self.sleeps.append, "now": lambda: NOW} | options
        return follow("example-ns", "example-job", CONTAINER, self.path, "example-project", **options)

    def test_the_stream_ends_while_running_reconnect_and_drop_repeats(self):
        self.pod_lists.insert(0, [])
        self.states = [POD]
        self.streams = [self.live[:2], self.live[1:]]
        self.assertEqual(self.follow(), RECORDS)
        self.assertEqual(self.sleeps, [1])
        self.assertEqual(len(self.log_commands), 2)
        self.assertIn(f"--since-time={TIMESTAMPS[1]}", self.log_commands[1])
        self.assertEqual(self.path.read_text(), "".join(self.frames))
        self.assertEqual(check_log(self.path), RECORDS)
        self.assertEqual(self.requests, [])

    def test_reconnect_refuses_a_repeat_with_a_different_checksum(self):
        different = encode({"kind": "result", "value": "not the first result"})[0]
        self.states = [POD]
        self.streams = [self.live[:1], [f"{TIMESTAMPS[0]} {different}"]]
        with self.assertRaisesRegex(RepeatedSequenceError, "line 2:"):
            self.follow()
        self.assertEqual(self.path.read_text(), self.frames[0])

    def test_end_is_done_without_waiting_for_kubectl_or_reading_pod_status(self):
        def stream():
            yield from self.live
            self.fail("read stdout after END")

        self.streams = [stream()]
        self.assertEqual(self.follow(), RECORDS)
        self.assertEqual(len(self.log_commands), 1)
        self.assertTrue(self.processes[0].killed)
        self.assertEqual(self.requests, [])
        self.assertEqual(check_log(self.path), RECORDS)

    def assert_failed(self, status, reason, **options):
        self.states = [{**POD, "status": status}]
        self.streams = [self.live[:1]]
        with self.assertRaisesRegex(FollowError, f"{POD_NAME} ended without END: {reason}"):
            self.follow(**options)
        self.assertEqual(self.path.read_text(), self.frames[0])
        self.assertEqual(self.requests, [])
        # The pod's status outlives the deleted Job beside the raw log, without the pod's spec.
        saved = json.loads(Path(f"{self.path}.pod-status.json").read_text(encoding="utf-8"))
        self.assertEqual(saved, {"name": POD_NAME, "status": status})

    def test_pod_failed_without_end_names_oomkilled(self):
        # The captured pod still reports Running after its container was OOMKilled.
        status = json.loads((TESTDATA / "pod-oomkilled.json").read_text(encoding="utf-8"))["status"]
        self.assert_failed(status, r"OOMKilled \(exit 128\); the Job: BackoffLimitExceeded",
                           job_failure=lambda: "BackoffLimitExceeded")

    def test_pod_failed_without_end_names_deadlineexceeded(self):
        # Only the Job controller reports DeadlineExceeded. The pod reports Error, exit 143.
        status = json.loads((TESTDATA / "pod-deadline.json").read_text(encoding="utf-8"))["status"]
        self.assert_failed(status, r"Error \(exit 143\); the Job: DeadlineExceeded",
                           job_failure=lambda: "DeadlineExceeded")

    def test_pod_gone_without_end_reads_cloud_logging_and_refuses_a_gap(self):
        self.states = [None]
        self.streams = [self.live[:1]]
        self.pages = [{"entries": [log_entry(0, self.frames[0]), log_entry(2, self.frames[2])]}]
        with self.assertRaisesRegex(SequenceGapError, "line 2:"):
            self.follow()
        self.assertEqual(len(self.requests), 1)
        request = self.requests[0]
        self.assertEqual(request["resourceNames"], ["projects/example-project"])
        self.assertEqual(request["orderBy"], "timestamp asc")
        for term in ('resource.type="k8s_container"', 'resource.labels.namespace_name="example-ns"',
                     'labels."k8s-pod/job-name"="example-job"', f'resource.labels.container_name="{CONTAINER}"',
                     f'resource.labels.pod_name="{POD_NAME}"', 'timestamp>="2026-01-01T00:00:00Z"'):
            self.assertIn(term, request["filter"])
        self.assertEqual(self.path.read_text(), self.frames[0])

    def test_a_pod_deleted_at_the_deadline_names_the_jobs_reason_after_cloud_logging(self):
        # The deadline probe's second run: the Job controller deleted the pod before a read of
        # its status, and Cloud Logging held no END.
        self.states = [None]
        self.streams = [self.live[:1]]
        self.pages = [{"entries": [log_entry(0, self.frames[0])]}]
        with self.assertRaisesRegex(MissingEndError, "line 2: missing END after Cloud Logging read; "
                                                     "the Job: DeadlineExceeded"):
            self.follow(job_failure=lambda: "DeadlineExceeded")

    def test_the_captured_cloud_logging_page_rebuilds_the_probe_run(self):
        # This sanitized Cloud Logging page contains the log of a probe Job whose pod is gone.
        page = json.loads((TESTDATA / "cloud-logging-entries.json").read_text(encoding="utf-8"))
        self.pod_lists = [[]]
        self.pages = [{"entries": page["entries"][-1:]}, page]
        records = self.follow(job_finished=lambda: True)
        self.assertEqual(records, check_log(TESTDATA / "copy_frames_probe.txt"))
        self.assertEqual(self.path.read_text(), (TESTDATA / "copy_frames_probe.txt").read_text())

    def test_pod_gone_can_finish_from_multiple_cloud_pages(self):
        self.states = [None]
        self.streams = [self.live[:1]]
        self.pages = [
            {"nextPageToken": "first"},
            {"entries": [log_entry(i, self.frames[i]) for i in range(2)], "nextPageToken": "last"},
            {"entries": [log_entry(i, self.frames[i]) for i in range(2, 4)]},
        ]
        self.assertEqual(self.follow(), RECORDS)
        self.assertEqual([r.get("pageToken") for r in self.requests], [None, "first", "last"])
        self.assertEqual(check_log(self.path), RECORDS)

    def test_finished_before_pod_discovery_finds_newest_pod_in_cloud_logging(self):
        self.pod_lists = [[]]
        self.pages = [
            {"entries": [log_entry(3, self.frames[3])]},
            {"entries": [log_entry(i, line) for i, line in enumerate(self.frames)]},
        ]
        self.assertEqual(self.follow(job_finished=lambda: True, job_placed=lambda: True,
                                     worker_cluster="example-worker"), RECORDS)
        newest, whole = self.requests
        self.assertEqual((newest["orderBy"], newest["pageSize"]), ("timestamp desc", 1))
        for request in (newest, whole):
            self.assertIn('resource.labels.cluster_name="example-worker"', request["filter"])
        self.assertNotIn("resource.labels.pod_name", newest["filter"])
        self.assertIn(f'resource.labels.pod_name="{POD_NAME}"', whole["filter"])
        self.assertEqual(self.log_commands, [])

    def test_finished_before_worker_placement_reads_no_pods_or_logs(self):
        self.pod_lists = []
        with self.assertRaisesRegex(MissingEndError, "Job finished before worker placement"):
            self.follow(job_placed=lambda: False, job_finished=lambda: True)
        self.assertEqual(self.log_commands, [])
        self.assertEqual(self.requests, [])

    def test_logging_uses_metadata_token_in_stdin_not_arguments(self):
        self.states = [None]
        self.streams = [self.live[:1]]
        curl_urls = []
        token = "sample-access-token"

        def run(args, *, input, **kwargs):
            if args[0] == "kubectl":
                return self.kubectl(args, **kwargs)
            self.assertEqual(args[:2], ["curl", "--disable"])
            self.assertTrue(all(token not in arg for arg in args))
            curl_urls.append(args[-1])
            if args[-1].startswith("http://metadata.google.internal/"):
                self.assertIn("Metadata-Flavor: Google", args)
                self.assertIsNone(input)
                return completed(args, {"access_token": token})
            self.assertIn("@-", args)
            self.assertEqual(input, f"Authorization: Bearer {token}\n")
            request = json.loads(args[args.index("--data-binary") + 1])
            self.assertEqual(request["resourceNames"], ["projects/example-project"])
            return completed(args, {"entries": [log_entry(i, self.frames[i]) for i in range(1, 4)]})

        self.assertEqual(self.follow(logging_page=None, run=run), RECORDS)
        self.assertEqual(curl_urls, [
            "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token",
            "https://logging.googleapis.com/v2/entries:list",
        ])
