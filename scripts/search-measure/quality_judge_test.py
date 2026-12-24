"""Exercise the relevance judge against loopback and a local Dispatch stand-in."""

import gzip
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
import unittest.mock
from collections import deque
from contextlib import redirect_stderr, redirect_stdout
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from uuid import uuid4

from dispatch_read import SEARCH_USER_AGENT
from quality_dispatch import ItemReads
from quality_gate import GATE_RECORD, compare, print_comparison
import quality_judge
from quality_judge import Judge, JudgePrompt, model_family
from quality_run import read_saved_run, write_saved_run
from quality_score_test import STAMP, FixtureReads, answer, request
from quality_score import ScoreRefused
from quality_set import REFERENCE_SET_ISSUE, SetRefused, read_set
from quality_set_test import DOC, ISSUE, ITEM, agent, context, data, header, held_out, json_lines, person
from score_set import main

SET_MODEL = "claude-opus-5-5"
OTHER_MODEL = "openai/gpt-6.2-sol"
PROMPT = '''# Relevance rubric

## System

```
Give each parcel result a grade.
```

## User

```
Query: {query}
Project: {project}
Context:
"""
{context}
"""
Item:
{item_text}
End item.
Answer: {"score": 2}
```

## Fields

The item is a parcel record.
'''
MOVED_LINE = "Follow the parcel rubric."
TWO_LINE_SYSTEM_PROMPT = PROMPT.replace("Give each parcel result a grade.",
                                        f"Give each parcel result a grade.\n{MOVED_LINE}")
MOVED_LINE_PROMPT = PROMPT.replace("Query: ", f"{MOVED_LINE}\nQuery: ")
EXTRA_A = "issue:ACME-2"
EXTRA_B = "issue:ACME-3"

STAND_IN = '''import json, os, pathlib, sys
root = pathlib.Path(os.environ["ARTIFACTS"])
args = sys.argv[1:]
assert args[0] == "artifact" and "--force" in args
with (root / "writes.jsonl").open("a") as log:
    log.write(json.dumps({"argv": args, "stdin": sys.stdin.read()}) + "\\n")
name = args[args.index("--name") + 1]
issue = args[args.index("--issue") + 1]
number = len(list(root.glob(f"{issue}.*.{name}"))) + 1
path = pathlib.Path(args[args.index("--path") + 1])
(root / f"{issue}.{number}.{name}").write_bytes(path.read_bytes())
'''


class JudgePromptTest(unittest.TestCase):
    def test_hash_distinguishes_a_line_moved_between_blocks(self):
        pinned = JudgePrompt.parse(TWO_LINE_SYSTEM_PROMPT)
        moved = JudgePrompt.parse(MOVED_LINE_PROMPT)
        self.assertEqual(f"{pinned.system}\n{pinned.user}", f"{moved.system}\n{moved.user}")
        self.assertNotEqual(pinned.hash, moved.hash)


class SetJudgePathsTest(unittest.TestCase):
    def test_set_judge_across_commands(self):
        edited = PROMPT.replace("Give each parcel result a grade.", "Grade the parcel result's usefulness.")
        other_model = "cohere/parcel-judge"
        ungraded = "Ungraded items (3):"
        missing = "no judge-prompt.md document"
        reference = REFERENCE_SET_ISSUE
        # P1 scores a published set. P2 scores local files with --no-judge. P3 gates with --no-judge.
        cases = [
            ("P1", reference, "set judge", "stored", {}),
            ("P1", reference, "another model", "regrade", {"model": other_model}),
            ("P1", reference, "another prompt", "regrade", {"alternate": edited}),
            ("P1", reference, "edited prompt", "regrade", {"published": edited}),
            ("P1", reference, "line moved to User", "regrade",
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P1", reference, "another header model", "regrade", {"header_model": other_model}),
            ("P1", reference, "no published prompt", missing, {"published": None}),
            ("P1", ISSUE, "set judge", "stored", {}),
            ("P1", ISSUE, "same prompt under another name", "stored", {"alternate": PROMPT}),
            ("P1", ISSUE, "another model", "regrade", {"model": other_model}),
            ("P1", ISSUE, "another prompt", "regrade", {"alternate": edited}),
            ("P1", ISSUE, "edited header prompt", "stored", {"published": edited}),
            ("P1", ISSUE, "line moved in header prompt", "stored",
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P2", reference, "set judge", "stored", {}),
            ("P2", reference, "another model", ungraded, {"model": other_model}),
            ("P2", reference, "another prompt", ungraded, {"alternate": edited}),
            ("P2", reference, "edited prompt", ungraded, {"published": edited}),
            ("P2", reference, "line moved to User", ungraded,
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P2", reference, "another header model", ungraded, {"header_model": other_model}),
            ("P2", reference, "no published prompt", missing, {"published": None}),
            ("P2", ISSUE, "set judge", "offline", {"model": SET_MODEL}),
            ("P2", ISSUE, "same prompt under another name", "stored", {"alternate": PROMPT}),
            ("P2", ISSUE, "another model", ungraded, {"model": other_model}),
            ("P2", ISSUE, "another prompt", ungraded, {"alternate": edited}),
            ("P2", ISSUE, "edited header prompt", "offline", {"published": edited}),
            ("P2", ISSUE, "line moved in header prompt", "offline",
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P3", reference, "set judge", "stored", {}),
            ("P3", reference, "another model", ungraded, {"model": other_model}),
            ("P3", reference, "another prompt", ungraded, {"alternate": edited}),
            ("P3", reference, "edited prompt", ungraded, {"published": edited}),
            ("P3", reference, "line moved to User", ungraded,
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P3", reference, "another header model", ungraded, {"header_model": other_model}),
            ("P3", reference, "no published prompt", missing, {"published": None}),
            ("P3", ISSUE, "set judge, published prompt", "stored", {}),
            ("P3", ISSUE, "edited header prompt", "stored", {"published": edited}),
            ("P3", ISSUE, "line moved in header prompt", "stored",
             {"pinned": TWO_LINE_SYSTEM_PROMPT, "published": MOVED_LINE_PROMPT}),
            ("P3", ISSUE, "set judge, no published prompt", "stored", {"published": None}),
            ("P3", ISSUE, "no published prompt or stored sample", "stored", {"published": None, "has_sample": False}),
            ("P3", ISSUE, "another model, no published prompt", missing, {"published": None, "model": other_model}),
            ("P3", ISSUE, "another prompt, no header document", ungraded, {"published": None, "alternate": edited}),
        ]
        for path, issue, case, expected, options in cases:
            with self.subTest(path=path, issue=issue, case=case), tempfile.TemporaryDirectory() as directory:
                self.check_case(Path(directory), path, issue, expected, **options)

    def check_case(self, directory, path, issue, expected, *, model=None, header_model=SET_MODEL,
                   published=PROMPT, alternate=None, pinned=PROMPT, has_sample=True):
        # The gate tests import the shared prompt fixtures from this module.
        from quality_gate_test import CHANGE, DispatchFixture

        held_id = next(qid for n in range(3, 20) if held_out(qid := f"A{n:03d}"))
        rows = [agent(qid, pool={ITEM: grade}, opened=[ITEM])
                for qid, grade in (("A001", 3), ("A002", 1), (held_id, 3))]
        if path == "P3" and issue == REFERENCE_SET_ISSUE:
            # A frozen reference set needs 300 agent queries. Only three have pool grades.
            rows.extend(agent(f"F{n:03d}", pool={}, opened=[]) for n in range(300 - len(rows)))
        set_bytes = data(*rows, meta={**header(frozen=path == "P3" or issue != REFERENCE_SET_ISSUE),
                                      "judge_model": header_model})
        client = DispatchFixture(rows)
        index = f"/api/v1/issues/{issue}/artifacts"
        client.routes[index] = []
        client.routes[f"/api/v1/issues/{ITEM.split(':', 1)[1]}"] = {"status": "todo", "title": "Parcel"}

        def publish_file(slug, content):
            client.routes[index].append({"kind": "file", "slug": slug, "versions": [{"number": 1}]})
            client.routes[f"{index}/{slug}/versions/1"] = content

        def sample(first, second):
            return json_lines({"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": first},
                              {"pair": f"A002|{ITEM}", "model": OTHER_MODEL, "score": second})

        if path != "P2":
            publish_file("set-v1-jsonl-gz", set_bytes)
        if has_sample:
            publish_file("judge2-sample-v1-jsonl", sample(3, 1))
        for doc, text in (("judge-prompt", published), ("alternate", alternate)):
            if text is not None:
                client.routes[index].append({"kind": "doc", "name": f"{doc}.md", "id": doc})
                client.routes[f"/api/v1/artifacts/{doc}/text"] = {"markdown": text}

        full = directory / "full.gz"
        # Only one pooled pair was retrieved. A new judge must still grade the whole pool.
        lines = [answer(row["id"], *((ITEM,) if row["id"] == held_id else ())) for row in rows]
        write_saved_run(full, {"mode": "full", "set_version": 1}, lines)
        if path == "P3":
            keywords = directory / "keywords.gz"
            write_saved_run(keywords, {"mode": "keywords_only", "set_version": 1}, lines)
            args = ["gate", "--issue", CHANGE, "--commit", "deadbeef", "--aim", "short", "--no-judge",
                    "--main-full", str(full), "--change-full", str(full),
                    "--main-keywords", str(keywords), "--change-keywords", str(keywords)]
        else:
            args = ["score", "--run", f"trial={full}", "--no-save"]
            if path == "P1":
                args += ["--set-version", "1"]
            else:
                set_file, sample_file = directory / "set.gz", directory / "sample.jsonl"
                set_file.write_bytes(set_bytes)
                sample_file.write_bytes(sample(1, 3))
                args += ["--set-file", str(set_file), "--sample", str(sample_file), "--no-judge"]
        if model is not None:
            args += ["--judge-model", model]
        if alternate is not None:
            args += ["--judge-prompt", "alternate.md"]
        token = directory / "gateway-token"
        token.write_text("fixture-key\n", encoding="utf-8")
        args += ["--set-issue", issue, "--model-under-test", "none", "--cache", str(directory / "cache"),
                 "--gateway-url", "http://127.0.0.1:1", "--gateway-token-file", str(token)]

        stdout, stderr = io.StringIO(), io.StringIO()
        with (unittest.mock.patch.object(quality_judge, "_REFERENCE_PROMPT_HASH", JudgePrompt.parse(pinned).hash),
              unittest.mock.patch.dict(os.environ, {"DISPATCH_BIN": "fixture-dispatch"}),
              unittest.mock.patch("score_set.ReadOnlyDispatch", return_value=client),
              unittest.mock.patch("quality_dispatch.subprocess.run", side_effect=client.dispatch),
              unittest.mock.patch("quality_judge._gateway_grade", return_value=({"grade": 0}, 1)) as grade,
              redirect_stdout(stdout), redirect_stderr(stderr)):
            status = main(args)
        out, err = stdout.getvalue(), stderr.getvalue()

        if expected not in ("stored", "offline", "regrade"):
            self.assertEqual(status, 1, (err or out).partition("\n")[0])
            self.assertEqual(out, "")
            self.assertIn(expected, err)
            grade.assert_not_called()
            self.assertEqual(client.records, {})
            return

        self.assertEqual((status, err), (0, ""))
        run_text = alternate if alternate is not None else published
        prompt = JudgePrompt.parse(run_text) if run_text is not None and expected != "offline" else None
        prompt_id = prompt.hash if prompt is not None else "judge-prompt.md"
        judge_id = f"{model or header_model}@{prompt_id}"
        self.assertIn(f"Judge {judge_id}: ", out)
        if expected in ("stored", "offline"):
            grade.assert_not_called()
            self.assertIn("0 judge calls; 0 unjudged pairs", out)
            agreement = "n/a over 0 pairs" if not has_sample else (
                "-1.000 over 2 pairs" if path == "P2" else "1.000 over 2 pairs")
            self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa {agreement}", out)
            if path == "P3":
                for side in ("main", "change"):
                    self.assertIn(f"{side} opened items graded 2 or 3: 2 of 3 graded", out)
                record, = client.history(CHANGE, GATE_RECORD)
                self.assertEqual(record["numbers"]["judge"], judge_id)
                self.assertFalse(any(name.startswith("judgments-") for name in client.names.values()))
            else:
                self.assertIn("Opened items graded 2 or 3: 2 of 3 graded", out)
                self.assertEqual(client.records, {})
            if expected == "offline":
                self.assertNotIn(index, client.reads)
            elif published is not None:
                self.assertIn("/api/v1/artifacts/judge-prompt/text", client.reads)
                if alternate is not None:
                    self.assertIn("/api/v1/artifacts/alternate/text", client.reads)
        else:
            self.assertIn("Opened items graded 2 or 3: 0 of 3 graded", out)
            self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa n/a over 3 pairs", out)
            self.assertCountEqual([call.args[0].model for call in grade.call_args_list],
                                  [model or header_model, OTHER_MODEL] * len(rows))
            # score --no-save uploads nothing: the new grades are kept in the cache instead.
            self.assertEqual(client.records, {})
            for judge_model in (model or header_model, OTHER_MODEL):
                judge = Judge(judge_model, prompt)
                kept = directory / "cache" / "judgments" / issue / judge.filename
                saved = list(map(json.loads, kept.read_bytes().splitlines()))
                self.assertCountEqual([(row["query"], row["item"], row["grade"], row["prompt"]) for row in saved],
                                      [(row["id"], ITEM, 0, judge.prompt.hash) for row in rows])
        if path == "P2":
            self.assertNotIn(f"{index}/judge2-sample-v1-jsonl/versions/1", client.reads)


class JudgeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.issue = ISSUE
        self.key = "sentinel-" + uuid4().hex
        self.token_file = Path(self.enterContext(tempfile.TemporaryDirectory())) / "token"
        self.token_file.write_text(self.key, encoding="utf-8")
        self.calls = []
        self.reads = []
        self.held_id = next(qid for n in range(4, 20) if held_out(qid := f"A{n:03d}"))
        self.script = deque()
        self.invalid_requests = []
        self.reply = lambda payload: '```json\n{"score": 2}\n```'
        executable = self.directory / "dispatch"
        executable.write_text(f"#!{sys.executable}\n{STAND_IN}", encoding="utf-8")
        executable.chmod(0o700)
        prompt_path = "/api/v1/artifacts/parcel-rubric/text"
        self.routes = {prompt_path: {"markdown": PROMPT},
                       f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []}}
        self.documents = [{"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"}]
        self.put("set-v1.jsonl.gz", self.set_bytes())
        self.put("judge2-sample-v1.jsonl", json_lines(
            {"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 3},
            {"pair": f"A002|{ITEM}", "model": OTHER_MODEL, "score": 1},
        ))
        for index in range(1, 15):
            key = f"ACME-{index}"
            self.routes[f"/api/v1/issues/{key}"] = {"key": key, "status": "todo", "title": f"Parcel {index}"}
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def respond(self, status, data):
                if not isinstance(data, bytes):
                    data = json.dumps(data).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("Dispatch User-Agent")
                fixture.reads.append(self.path)
                route = self.path
                prefix = f"/api/v1/issues/{fixture.issue}/artifacts"
                if route == prefix:
                    self.respond(200, fixture.index())
                elif route.startswith(prefix + "/"):
                    slug, _, number = route.removeprefix(prefix + "/").split("/")
                    match = next((entry for entry in fixture.index() if entry.get("slug") == slug), None)
                    if match is None:
                        self.respond(404, {})
                        return
                    self.respond(200, (fixture.directory / f"{fixture.issue}.{number}.{match['name']}").read_bytes())
                elif route in fixture.routes:
                    self.respond(200, fixture.routes[route])
                else:
                    self.respond(404, {})

            def do_POST(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("gateway User-Agent")
                if self.path != "/v1/chat/completions" or self.headers.get("Authorization") != "Bearer " + fixture.key:
                    fixture.invalid_requests.append("invalid gateway path or authorization")
                    self.respond(401, {})
                    return
                payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                fixture.calls.append(payload)
                if fixture.script:
                    status, content = fixture.script.popleft()
                else:
                    status, content = 200, fixture.reply(payload)
                if status != 200:
                    self.respond(status, {"error": content})
                else:
                    if isinstance(content, dict):
                        self.respond(200, {"choices": [content]})
                        return
                    self.respond(200, {"choices": [{"message": {"content": content}}]})

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .05}, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.env = {**os.environ, "DISPATCH_URL": self.url, "DISPATCH_TOKEN_FILE": "",
                    "DISPATCH_TOKEN": "stand-in-dispatch", "DISPATCH_BIN": str(executable),
                    "ARTIFACTS": str(self.directory), "TMPDIR": str(self.directory), "NO_PROXY": "127.0.0.1",
                    "no_proxy": "127.0.0.1", "ANTHROPIC_BASE_URL": self.url}

    def set_bytes(self):
        rows = [agent(qid, pool={ITEM: 1 if qid == "A002" else 3}, opened=[ITEM])
                for qid in ("A001", "A002", "A003", self.held_id)] + [person()]
        return data(*rows)

    def put(self, name, contents, *, version=1):
        (self.directory / f"{self.issue}.{version}.{name}").write_bytes(contents)

    def index(self):
        files = {}
        for path in sorted(self.directory.glob(f"{self.issue}.*")):
            _, number, name = path.name.split(".", 2)
            slug = name.replace(".", "-")
            file = files.setdefault(name, {"name": name, "slug": slug, "kind": "file", "versions": []})
            file["versions"].append({"number": int(number), "token": "sha256:" + hashlib.sha256(path.read_bytes()).hexdigest()})
        return [*self.documents, *files.values()]

    def command(self, *args, expected=0):
        completed = subprocess.run([sys.executable, "score_set.py", *args], env=self.env,
                                   stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15)
        for text in (completed.stdout, completed.stderr, *completed.args):
            self.assertNotIn(self.key, text)
        self.assertEqual(completed.returncode, expected, completed.stderr)
        self.assertEqual(self.invalid_requests, [])
        for path in self.directory.rglob("*"):
            if path.is_file():
                self.assertNotIn(self.key.encode(), path.read_bytes(), str(path))
        return completed.stdout, completed.stderr

    def write_run(self, path, line):
        set_path = self.directory / f"{self.issue}.1.set-v1.jsonl.gz"
        queries = read_set(set_path.read_bytes(), self.issue).queries
        lines = [line, *(answer(query.id) for query in queries if query.id != line["id"])]
        write_saved_run(path, {"mode": "full", "set_version": 1}, lines)

    def score(self, *args, expected=0, line=None, models=("gemini-2",), save=False):
        path = self.directory / "run.gz"
        if line is None:
            line = answer("A001", EXTRA_A, EXTRA_B)
        self.write_run(path, line)
        tested = [word for model in models for word in ("--model-under-test", model)]
        saving = [] if save else ["--no-save"]
        return self.command("score", "--set-issue", ISSUE, "--run", f"trial={path}", "--cache",
                            str(self.directory / "cache"), "--gateway-token-file", str(self.token_file), *saving,
                            *tested, *args, expected=expected)

    def written(self):
        path = self.directory / "writes.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def judgment_writes(self):
        return [write for write in self.written()
                if write["argv"][write["argv"].index("--name") + 1].startswith("judgments-")]

    def kept(self, model):
        judge = Judge(model, JudgePrompt.parse(PROMPT))
        return self.directory / "cache" / "judgments" / ISSUE / judge.filename

    def artifact(self, model, version=1):
        judge = Judge(model, JudgePrompt.parse(PROMPT))
        return self.directory / f"{ISSUE}.{version}.{judge.filename}"

    def add_prompt(self, markdown):
        name, doc_id = "parcel-alternate.md", "parcel-alternate"
        self.documents.append({"kind": "doc", "name": name, "id": doc_id})
        path = f"/api/v1/artifacts/{doc_id}/text"
        self.routes[path] = {"markdown": markdown}
        return name, path

    def test_other_model_with_named_prompt_does_not_read_malformed_header_prompt(self):
        header_path = "/api/v1/artifacts/parcel-rubric/text"
        self.routes[header_path] = {"markdown": "# Missing prompt blocks"}
        name, path = self.add_prompt(PROMPT)
        run_model = "cohere/parcel-judge"
        out, _ = self.score("--judge-model", run_model, "--judge-prompt", name, line=answer("A001", ITEM))
        self.assertIn(f"Judge {run_model}@{JudgePrompt.parse(PROMPT).hash}:", out)
        self.assertIn(path, self.reads)
        self.assertNotIn(header_path, self.reads)

    def test_malformed_named_prompt_refusal_includes_document_name(self):
        name, _ = self.add_prompt("# Missing prompt blocks")
        _, err = self.score("--judge-prompt", name, expected=1, line=answer("A001", ITEM))
        self.assertIn(f"{name}: judge prompt: expected a fenced block under ## System", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_named_prompt_with_different_text_grades_the_pool_baseline_and_second_sample(self):
        system = "Grade the usefulness of the parcel result."
        markdown = PROMPT.replace("Give each parcel result a grade.", system).replace("Query:", "Parcel query:")
        name, path = self.add_prompt(markdown)
        prompt = JudgePrompt.parse(markdown)
        self.reply = lambda _: '{"score": 1}'
        query_set = read_set(self.set_bytes(), ISSUE)
        baseline = self.directory / "baseline.gz"
        full = [f"issue:ACME-{n}" for n in range(2, 13)]
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": query.id, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4, "degraded": None,
             "results": [[key, key[6:]] for key in full] if (mode, query.id) == ("full", "A001") else []}
            for mode in ("full", "keywords_only") for query in query_set.queries
        ))))
        out, _ = self.score("--judge-prompt", name, "--baseline", str(baseline), line=answer("A001", ITEM), save=True)
        self.assertIn(path, self.reads)
        self.assertIn("/api/v1/artifacts/parcel-rubric/text", self.reads)
        self.assertIn(f"/api/v1/issues/{ISSUE}/artifacts/judge2-sample-v1-jsonl/versions/1", self.reads)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        pool = {(query.id, key) for query in query_set.queries for key in query.pool}
        for model, pairs in ((SET_MODEL, pool | {("A001", key) for key in full[:10]}), (OTHER_MODEL, pool)):
            filename = f"judgments-{model.replace('/', '-')}-{prompt.hash}.jsonl"
            rows = list(map(json.loads, (self.directory / f"{ISSUE}.1.{filename}").read_bytes().splitlines()))
            self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in rows],
                                  [(qid, key, 1) for qid, key in pairs])
            queries = {query.id: query for query in query_set.queries}
            self.assertCountEqual(
                [call["messages"] for call in self.calls if call["model"] == model],
                [[{"role": "system", "content": system},
                  {"role": "user", "content": prompt.fill(queries[qid], f"Issue ACME-{n} [todo]: Parcel {n}")}]
                 for qid, key in pairs for n in [key.split("-")[-1]]],
            )
        # A local set still needs the named document and its judgments, even if the header's document is absent.
        self.documents.pop(0)
        self.reads.clear()
        out, _ = self.local_score("--judge-prompt", name, line=answer("A001", ITEM))
        self.assertIn(f"{SET_MODEL}@{prompt.hash}: 0 judge calls", out)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        self.assertNotIn(f"/api/v1/issues/{ISSUE}/artifacts/judge2-sample-v1-jsonl/versions/1", self.reads)

    def test_promptless_scoring_refuses_an_alternate_prompt_by_name(self):
        with self.assertRaisesRegex(ScoreRefused, "parcel-alternate.md"):
            quality_judge.check_judging(read_set(self.set_bytes(), ISSUE), None, no_judge=True,
                                       judge_prompt="parcel-alternate.md", models_under_test=())

    def test_promptless_preparation_refuses_local_judgments(self):
        setup = quality_judge.check_judging(read_set(self.set_bytes(), ISSUE), None, no_judge=True,
                                           models_under_test=())
        path = self.write_local_judgments({"item": ITEM, "grade": 0})
        with self.assertRaisesRegex(ScoreRefused,
                                    "a local judgments file needs the judge prompt to check its prompt hash"):
            quality_judge.prepare_judgments(setup, Path(path).read_bytes())

    def test_preview_fills_found_context_and_joins_version_one_by_id(self):
        later = self.directory / "later.gz"
        later.write_bytes(data(agent("A002", context=context(False)),
                               agent("A001", context=context(), filters={"project": "ACME"}), meta=header(2)))
        original = self.directory / f"{ISSUE}.1.set-v1.jsonl.gz"
        for path, qid, extra, slot, project in (
            (later, "A001", [], context()["text"], "ACME"),
            (later, "A002", [], "", "none"),
            (original, "A001", ["--context-file", str(later)], context()["text"], "none"),
        ):
            with self.subTest(file=path.name, qid=qid):
                out, _ = self.command("read-set", "--issue", ISSUE, "--file", str(path), "--show-prompt", qid, *extra)
                self.assertIn(f'Context:\n"""\n{slot}\n"""', out)
                self.assertIn(f"Project: {project}", out)
                self.assertIn("Item:\n<item text>\nEnd item.", out)
                self.assertIn('Answer: {"score": 2}', out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_two_missing_grades_write_one_version_and_are_reused(self):
        self.put("set-v2.jsonl.gz", data(agent("A001", context=context()), meta={**header(2), "judge_model": SET_MODEL}))
        out, _ = self.score("--set-version", "1", save=True)
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa 1.000 over 2 pairs", out)
        writes = self.judgment_writes()
        self.assertEqual(len(writes), 1)
        argv = writes[0]["argv"]
        self.assertEqual(argv[argv.index("--issue") + 1], ISSUE)
        self.assertEqual(writes[0]["stdin"], "")
        self.assertEqual(len(self.calls), 2)
        for payload in self.calls:
            self.assertEqual(payload["model"], SET_MODEL)
            self.assertEqual([message["role"] for message in payload["messages"]], ["system", "user"])
            self.assertEqual(payload["messages"][0]["content"], "Give each parcel result a grade.")
            self.assertIn(context()["text"], payload["messages"][1]["content"])
        self.assertIn(f"{SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}", out)
        grades = [json.loads(line) for line in self.artifact(SET_MODEL).read_bytes().splitlines()]
        self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in grades],
                              [("A001", EXTRA_A, 2), ("A001", EXTRA_B, 2)])
        for row in grades:
            self.assertEqual(row["model"], SET_MODEL)
            self.assertEqual(row["prompt"], hashlib.sha256((JudgePrompt.parse(PROMPT).system + "\n" +
                                                           JudgePrompt.parse(PROMPT).user).encode()).hexdigest()[:12])
            self.assertRegex(row["at"], r"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:Z|\+00:00)$")
        self.calls.clear()
        out, _ = self.score("--set-version", "1", save=True)
        self.assertIn("0 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.judgment_writes(), writes)

        # The next run must read the newest version, not just the first.
        third = "issue:ACME-4"
        self.score("--set-version", "1", line=answer("A001", EXTRA_A, EXTRA_B, third), save=True)
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(len(self.judgment_writes()), 2)
        self.assertEqual(len(self.artifact(SET_MODEL, 2).read_bytes().splitlines()), 3)
        self.calls.clear()
        self.score("--set-version", "1", line=answer("A001", EXTRA_A, EXTRA_B, third), save=True)
        self.assertEqual(self.calls, [])
        self.assertEqual(len(self.judgment_writes()), 2)

    def test_no_save_uploads_nothing_and_keeps_new_grades_for_the_next_run(self):
        # score --no-save writes nothing to Dispatch, judgments included: the two new grades stay in the
        # cache, and the next --no-save run with that cache reads them and calls the judge for none.
        # The fake dispatch command logs every upload (writes.jsonl), so an upload of the grades,
        # as the release before made, fails the first assertion.
        self.put("set-v2.jsonl.gz", data(agent("A001", context=context()), meta={**header(2), "judge_model": SET_MODEL}))
        out, _ = self.score("--set-version", "1")
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.written(), [])
        self.assertFalse(self.artifact(SET_MODEL).exists())
        self.assertIn(f"Kept 2 new grades in {self.kept(SET_MODEL)}", out)
        kept = [json.loads(line) for line in self.kept(SET_MODEL).read_bytes().splitlines()]
        self.assertCountEqual([(row["query"], row["item"], row["grade"]) for row in kept],
                              [("A001", EXTRA_A, 2), ("A001", EXTRA_B, 2)])
        self.calls.clear()
        out, _ = self.score("--set-version", "1")
        self.assertIn("0 judge calls; 0 unjudged pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_new_judge_grades_original_pools_both_baseline_modes_and_later(self):
        named = "issue:ACME-8"
        opened = "issue:ACME-14"
        p = {**person(), "named": [named], "pool": {named: 3}}
        self.put("set-v1.jsonl.gz", data(agent(pool={opened: 3}, opened=[opened]),
                                        agent("A002", pool={ITEM: 2}, opened=[ITEM]), p,
                                        meta={**header(), "judge_model": SET_MODEL}))
        baseline = self.directory / "baseline.gz"
        full = [f"issue:ACME-{index}" for index in range(1, 12)]
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": qid, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4,
             "degraded": None, "results": [[key, key[6:]] for key in keys]}
            for mode, hits in (("full", full), ("keywords_only", ["issue:ACME-12"]))
            for qid, keys in (("A001", hits), ("A002", []), ("P001", []))
        ))))

        def reply(payload):
            user = payload["messages"][1]["content"]
            grade = 1 if "Issue ACME-14 " in user else 2
            return json.dumps({"score": grade})

        self.reply = reply
        later = "issue:ACME-13"
        name, _ = self.add_prompt(PROMPT)
        out, _ = self.score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, "--judge-prompt", name,
                            "--baseline", str(baseline), line=answer("A001", later), save=True)
        self.assertIn("/api/v1/artifacts/parcel-rubric/text", self.reads)
        self.assertIn(f"second judge {SET_MODEL}: linear weighted kappa 0.000 over 3 pairs", out)
        first = {(row["query"], row["item"]): row["grade"]
                 for row in map(json.loads, self.artifact(OTHER_MODEL).read_bytes().splitlines())}
        expected = {("A001", key) for key in (*full[:10], opened, "issue:ACME-12", later)} | {
            ("A002", ITEM), ("P001", named),
        }
        self.assertEqual(first.keys(), expected)
        self.assertEqual(sum(call["model"] == OTHER_MODEL for call in self.calls), len(expected))
        self.assertFalse(any(call["model"] == SET_MODEL for call in self.calls))
        self.assertEqual(first["A001", opened], 1)
        relevant_agent_pools = [qid for qid, key in (("A001", opened), ("A002", ITEM)) if first[qid, key] >= 2]
        self.assertEqual(relevant_agent_pools, ["A002"])
        self.assertIn("Opened items graded 2 or 3: 1 of 2 graded", out)
        self.assertIn("Named items graded 2 or 3: 1 of 1 graded", out)
        self.assertEqual(len(self.judgment_writes()), 1)
        self.assertFalse(self.artifact(SET_MODEL).exists())

    def test_no_judge_compares_a_new_judge_with_the_saved_second_judge_on_shared_pairs(self):
        run_model = "cohere/parcel-judge"
        prompt = JudgePrompt.parse(PROMPT)
        self.put("judge2-sample-v1.jsonl", json_lines({"pair": f"A003|{ITEM}", "model": OTHER_MODEL, "score": 0}))
        first_grades = quality_judge.pool_grades(read_set(self.set_bytes(), ISSUE))
        first_grades["A001", EXTRA_A] = 3
        second_grades = {("A001", ITEM): 3, ("A002", ITEM): 1, ("A001", EXTRA_A): 0}
        for model, grades in ((run_model, first_grades), (OTHER_MODEL, second_grades)):
            self.put(Judge(model, prompt).filename, json_lines(*(
                {"query": qid, "item": item, "grade": grade, "model": model, "prompt": prompt.hash, "at": STAMP}
                for (qid, item), grade in grades.items()
            )))
        out, _ = self.score("--judge-model", run_model, "--no-judge", line=answer("A001", EXTRA_A))
        self.assertIn(f"Judge {run_model}@{prompt.hash}: 0 judge calls", out)
        self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa 1.000 over 2 pairs", out)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_run_judge_in_stored_second_judges_family_refuses_before_item_reads(self):
        run_model = "openai/gpt-4"
        out, err = self.score("--judge-model", run_model, expected=1)
        self.assertEqual(out, "")
        self.assertIn(f"stored second judge {OTHER_MODEL} shares the openai family with judge {run_model}", err)
        self.assertIn("--second-judge", err)
        self.assertFalse(any(path in self.reads for path in (f"/api/v1/issues/{key[6:]}"
                                                            for key in (ITEM, EXTRA_A, EXTRA_B))))
        self.assertFalse((self.directory / "cache").exists())
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_second_judge_override_grades_the_drawn_pairs_in_its_own_document(self):
        model, second = "openai/gpt-4", "cohere/parcel-judge"
        self.put("set-v1.jsonl.gz", data(
            agent(pool={ITEM: 3, EXTRA_A: 0}), agent("A002", pool={ITEM: 3}), meta={**header(), "judge_model": SET_MODEL}))
        self.reply = lambda payload: json.dumps({
            "score": 0 if "Issue ACME-2 " in payload["messages"][1]["content"] else 3,
        })
        out, _ = self.score("--judge-model", model, "--second-judge", second, line=answer("A001", EXTRA_B), save=True)
        self.assertIn(f"second judge {second}: linear weighted kappa 1.000 over 3 pairs", out)
        rows = list(map(json.loads, self.artifact(second).read_bytes().splitlines()))
        self.assertCountEqual([(row["query"], row["item"], row["grade"], row["model"]) for row in rows],
                              [("A001", ITEM, 3, second), ("A001", EXTRA_A, 0, second), ("A002", ITEM, 3, second)])
        self.assertEqual(sum(call["model"] == second for call in self.calls), 3)
        self.assertEqual(len(self.judgment_writes()), 2)

    def test_new_judge_grades_raw_baseline_hits_but_only_scored_trial_hits(self):
        excluded = "issue:ACME-4"
        self.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}"]["children"] = [{"key": "ACME-4"}]
        self.routes["/api/v1/issues/ACME-4"]["children"] = []
        self.put("set-v1.jsonl.gz", data(agent(), agent("A003"), meta={**header(), "judge_model": SET_MODEL}))
        baseline = self.directory / "baseline.gz"
        baseline.write_bytes(gzip.compress(json_lines(*(
            {"id": qid, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 4,
             "degraded": None, "results": [[excluded, "ACME-4"]] if qid == "A001" else []}
            for mode in ("full", "keywords_only") for qid in ("A001", "A003")
        ))))
        self.score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, "--baseline", str(baseline),
                   line=answer("A003", excluded, ITEM), save=True)
        rows = list(map(json.loads, self.artifact(OTHER_MODEL).read_bytes().splitlines()))
        self.assertEqual({row["query"] for row in rows if row["item"] == excluded}, {"A001"})

    def test_scoring_commands_require_explicit_models_or_none(self):
        commands = [("score",), ("outcome", "--later-full", "full.gz", "--later-keywords", "keywords.gz"),
                    ("production",), ("gate", "--issue", ISSUE, "--commit", "deadbeef")]
        for args in commands:
            for options in ((), ("--model-under-test", "none", "--model-under-test", "gemini-2")):
                with self.subTest(command=args[0], options=options):
                    out, err = self.command(*args, *options, expected=1)
                    self.assertEqual(out, "")
                    self.assertIn("--model-under-test", err)
                    self.assertIn("none", err)
                    self.assertEqual(len(err.splitlines()), 1)
        self.assertEqual(self.reads, [])
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_model_selection_normalizes_names_and_refuses_conflicts(self):
        parse = quality_judge.parse_models_under_test
        check = quality_judge._checked_second_judge
        for tested, models, second in (
            (["none"], (), None),
            (["gemini-2", "cohere-rerank"], ("gemini-2", "cohere-rerank"), None),
            (["gpt-4"], ("gpt-4",), "gemini-2"),
        ):
            with self.subTest(tested=tested, second=second):
                self.assertEqual(parse(tested), models)
                self.assertEqual(check(SET_MODEL, models, second), second or OTHER_MODEL)
        for judge, tested, second, reason in (
            (SET_MODEL, [], None, r"--model-under-test.*none"),
            (SET_MODEL, ["none", "gemini-2"], None, "do not combine"),
            (SET_MODEL, ["bedrock/anthropic.claude-sonnet"], None, "judge .* shares the anthropic family"),
            (SET_MODEL, ["none"], "claude-sonnet", "second judge .* with judge"),
            (SET_MODEL, ["cohere-rerank"], "cohere/second", "second judge .* shares the cohere family"),
            (SET_MODEL, ["gpt-4"], None, "second judge .* shares the openai family"),
            (OTHER_MODEL, ["claude-sonnet"], None, "second judge .* shares the anthropic family"),
        ):
            with self.subTest(judge=judge, tested=tested, second=second):
                with self.assertRaisesRegex(ScoreRefused, reason):
                    check(judge, parse(tested), second)

    def test_moonshot_family_allows_all_candidates_and_refuses_moonshot_under_test(self):
        candidates = ("cohere/rerank-v4.0-pro", "cohere/rerank-v4.0-fast",
                      "google/semantic-ranker-default-005", "claude-opus-5-5")
        second = "kimi-k3.1-pro"
        self.assertEqual(model_family(second), "moonshot")
        self.assertEqual(model_family("moonshot/kimi-k3.1-pro"), "moonshot")
        out, _ = self.score("--judge-model", OTHER_MODEL, "--second-judge", second, models=candidates)
        self.assertIn(f"Judge {OTHER_MODEL}@", out)
        self.assertIn(f"second judge {second}:", out)
        self.assertEqual({call["model"] for call in self.calls}, {OTHER_MODEL, second})
        calls, writes = len(self.calls), len(self.written())
        for primary, models, reason in (
            (OTHER_MODEL, (*candidates, "kimi-k3.1-pro"), "second judge .* shares the moonshot family"),
            (OTHER_MODEL, (*candidates, "moonshot/another-model"), "second judge .* shares the moonshot family"),
            ("moonshot/kimi-primary", candidates, "second judge .* shares the moonshot family with judge"),
        ):
            with self.subTest(primary=primary, models=models):
                _, err = self.score("--judge-model", primary, "--second-judge", second,
                                    models=models, expected=1)
                self.assertRegex(err, reason)
                self.assertEqual(len(self.calls), calls)
                self.assertEqual(len(self.written()), writes)
        with self.assertRaisesRegex(ScoreRefused, "unknown model route"):
            model_family("unknownroute/kimi-k3.1-pro")

    def test_no_judge_also_checks_the_default_second_judge(self):
        (self.directory / f"{ISSUE}.1.judge2-sample-v1.jsonl").unlink()
        _, err = self.score("--no-judge", models=("gpt-4",), expected=1)
        self.assertRegex(err, "second judge .* shares the openai family")
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_failed_query_report_sorts_tuning_ids_and_counts_held_out(self):
        later_id = next(qid for qid in (f"A{n:03d}" for n in range(4, 20)) if not held_out(qid))
        ids = (later_id, "A003", self.held_id)
        self.put("set-v1.jsonl.gz", data(*(agent(qid) for qid in ids), meta={**header(), "judge_model": SET_MODEL}))
        path = self.directory / "failed.gz"
        write_saved_run(path, {"mode": "full", "set_version": 1}, [
            answer(qid, requests=[request(503), request(503)]) for qid in ids
        ])
        out, _ = self.command("score", "--set-issue", ISSUE, "--run", f"failed={path}", "--no-judge", "--no-save",
                              "--model-under-test", "gemini-2", "--cache", str(self.directory / "cache"))
        self.assertIn(f"Failed queries, tuning: A003, {later_id}", out)
        self.assertIn("Failed queries, held-out: 1", out)
        self.assertNotIn(self.held_id, out)

    def test_family_refusal_precedes_gateway_calls_or_writes(self):
        for model, message in (("anthropic/claude-sonnet", "shares the anthropic family"),
                               ("openai/gpt-4", "second judge .* shares the openai family"),
                               ("unknown-parcel-model", "unknown model name: unknown-parcel-model")):
            with self.subTest(model=model):
                _, err = self.score(models=("gemini-2", model), expected=1)
                self.assertRegex(err, message)
        _, err = self.score("--judge-model", "unknown-parcel-model", expected=1)
        self.assertIn("unknown model name: unknown-parcel-model", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])
        for model, family in (("gpt-4", "openai"), ("o3", "openai"), ("text-embedding-3", "openai"),
                              ("text-embedding-004", "google"), ("gecko", "google"), ("gemini-2", "google"),
                              ("titan-2", "amazon"), ("nova", "amazon"), ("embed-english-v3", "cohere"),
                              ("cohere-rerank", "cohere"), ("voyage-v3", "voyage"), ("qwen3", "alibaba")):
            self.assertEqual(model_family(model), family)

    def test_routed_model_family_checks_refuse_matches_and_unknown_routes(self):
        for model, family in (
            ("bedrock/anthropic.claude-sonnet", "anthropic"),
            ("bedrock/cohere.embed-english-v3", "cohere"),
            ("bedrock/amazon.titan-embed-v2", "amazon"),
            ("vertex_ai/gemini-2", "google"),
            ("vertex_ai/claude-sonnet", "anthropic"),
            ("openai/gpt-4", "openai"),
        ):
            with self.subTest(model=model):
                judge = f"{family}/judge"
                _, err = self.score("--judge-model", judge, models=(model,), expected=1)
                self.assertIn(f"judge {judge} shares the {family} family", err)
        _, err = self.score(models=("unknownroute/x",), expected=1)
        self.assertIn("unknownroute", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_bedrock_versions_regions_and_provider_aliases(self):
        for model, family in (
            ("bedrock/anthropic.claude-3-5-sonnet-20240620-v1:0", "anthropic"),
            ("bedrock/us.anthropic.claude-3-5-sonnet-20240620-v1:0", "anthropic"),
            ("bedrock/eu.anthropic.claude-3-5-sonnet-20240620-v1:0", "anthropic"),
            ("bedrock/apac.anthropic.claude-3-5-sonnet-20240620-v1:0", "anthropic"),
            ("bedrock/qwen.qwen3-32b-v1:0", "alibaba"),
        ):
            with self.subTest(model=model):
                self.assertEqual(model_family(model), family)
        with self.assertRaisesRegex(ScoreRefused, "unknown Bedrock provider"):
            model_family("bedrock/us.parcel.model-v1:0")

    def test_other_judge_keeps_unjudged_first_hit_at_its_rank_and_retries_it(self):
        self.put("set-v1.jsonl.gz", data(agent("A003", pool={ITEM: 3}, opened=[ITEM]),
                                        meta={**header(), "judge_model": SET_MODEL}))
        main, change = (self.directory / name for name in ("main.gz", "change.gz"))
        self.write_run(main, answer("A003", ITEM))
        self.write_run(change, answer("A003", EXTRA_A, ITEM))

        def reply(payload):
            if "Issue ACME-2 " in payload["messages"][1]["content"]:
                return '{"score": true}'
            return '{"score": 2}'

        self.reply = reply
        options = ("score", "--set-issue", ISSUE, "--run", f"main={main}", "--run", f"change={change}",
                   "--compare", "main", "change", "--model-under-test", "gemini-2", "--judge-model", OTHER_MODEL,
                   "--second-judge", SET_MODEL,
                   "--gateway-token-file", str(self.token_file), "--cache", str(self.directory / "cache"), "--no-save")
        out, _ = self.command(*options)
        _, change_report = out.split("change: degraded")
        tuning = next(line for line in change_report.splitlines() if line.startswith("Part (a) tuning:"))
        self.assertIn("success@1 0.000", tuning)
        self.assertIn("MRR@10 0.500", tuning)
        self.assertIn("nDCG@10 (stored) 0.631", tuning)
        self.assertIn("1 unjudged pairs", out)
        self.assertIn(f"{OTHER_MODEL} A003 {EXTRA_A}: malformed answer", out)
        rows = list(map(json.loads, self.kept(OTHER_MODEL).read_bytes().splitlines()))
        grades = {(row["query"], row["item"]): row["grade"] for row in rows}
        self.assertEqual(grades, {("A003", ITEM): 2, ("A003", EXTRA_A): None})
        query_set = read_set((self.directory / f"{ISSUE}.1.set-v1.jsonl.gz").read_bytes(), ISSUE)
        report = io.StringIO()
        with redirect_stdout(report):
            print_comparison(compare(query_set, {"main": read_saved_run(main), "change": read_saved_run(change)},
                                     OTHER_MODEL, grades, []))
        self.assertIn("Lost first relevant hit, tuning: A003", report.getvalue())
        self.assertEqual(sum("Issue ACME-2 " in call["messages"][1]["content"] for call in self.calls), 2)

        self.calls.clear()
        self.reply = lambda payload: '{"score": 2}'
        out, _ = self.command(*options)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        [retried] = self.calls
        self.assertIn("Issue ACME-2 ", retried["messages"][1]["content"])

    def test_malformed_is_retried_once_then_asked_again_by_a_later_run(self):
        self.script.extend([(200, '{"score": true}'), (200, self.key)])
        line = answer(self.held_id, EXTRA_A, ITEM)
        out, _ = self.score(line=line, save=True)
        self.assertEqual(len(self.calls), 2)
        self.assertIn("2 judge calls; 1 unjudged pairs", out)
        self.assertIn("unjudged pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        self.assertIn("Part (a) whole: success@1 0.000", out)
        [row] = map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines())
        self.assertIsNone(row["grade"])
        self.assertEqual(row["unjudged"], "malformed answer")
        # An unjudged pair holds no grade: the next run asks for it again and keeps the grade.
        self.calls.clear()
        out, _ = self.score(line=line, save=True)
        self.assertEqual(len(self.calls), 1)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        [row] = map(json.loads, self.artifact(SET_MODEL, version=2).read_bytes().splitlines())
        self.assertEqual((row["item"], row["grade"]), (EXTRA_A, 2))
        self.assertNotIn("unjudged", row)

    def test_content_filter_keeps_grade_zero_in_rank_and_is_not_asked_again(self):
        # Refuse both halves. Even a parseable grade cannot override content_filter.
        def reply(payload):
            content = "" if "Issue ACME-2 " in payload["messages"][1]["content"] else '{"score": 3}'
            return {"finish_reason": "content_filter", "message": {"content": content}}

        self.reply = reply
        path = self.directory / "held-run.gz"
        self.write_run(path, answer(self.held_id, EXTRA_B, ITEM))
        options = ["--run", f"held={path}"]
        line = answer("A003", EXTRA_A, ITEM)
        out, _ = self.score(*options, line=line, save=True)
        self.assertEqual(len(self.calls), 2)
        self.assertIn("2 refused pairs", out)
        self.assertIn("refused pairs, held-out: 1", out)
        self.assertIn(f"A003 {EXTRA_A}: finish_reason content_filter", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_B}", out)
        self.assertIn("success@1 0.000", out)
        self.assertIn("MRR@10 0.500", out)
        self.assertIn("nDCG@10 0.631", out)
        expected = {("A003", EXTRA_A), (self.held_id, EXTRA_B)}
        rows = list(map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines()))
        self.assertEqual({(row["query"], row["item"]) for row in rows}, expected)
        for row in rows:
            self.assertEqual(set(row), {"query", "item", "grade", "refused", "model", "prompt", "at"})
            self.assertIsNone(row["grade"])
            self.assertEqual(row["refused"], "finish_reason content_filter")
        self.calls.clear()
        out, _ = self.score(*options, line=line, save=True)
        self.assertEqual(self.calls, [])
        self.assertEqual(len(self.judgment_writes()), 1)
        self.assertIn("2 refused pairs", out)
        self.assertIn("MRR@10 0.500", out)

    def test_local_extra_grade_does_not_switch_default_judging_off(self):
        local = self.directory / "local.jsonl"
        local.write_bytes(json_lines({"query": "A001", "item": EXTRA_A, "grade": 1,
                                      "model": SET_MODEL, "prompt": JudgePrompt.parse(PROMPT).hash, "at": STAMP}))
        out, _ = self.score("--judgments", str(local), save=True)
        self.assertIn("1 judge calls; 0 unjudged pairs", out)
        self.assertEqual(len(self.calls), 1)
        self.assertIn("Issue ACME-3", self.calls[0]["messages"][1]["content"])
        [record] = map(json.loads, self.artifact(SET_MODEL).read_bytes().splitlines())
        self.assertEqual(record["item"], EXTRA_B)

    def local_score(self, *args, **kwargs):
        local_set = self.directory / "local-set.gz"
        local_set.write_bytes(self.set_bytes())
        local_sample = self.directory / "local-sample.jsonl"
        local_sample.write_bytes(json_lines(
            {"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 1},
            {"pair": f"A002|{ITEM}", "model": OTHER_MODEL, "score": 3},
        ))
        return self.score("--set-file", str(local_set), "--sample", str(local_sample), "--no-judge", *args, **kwargs)

    def write_local_judgments(self, *rows):
        path = self.directory / "local-judgments.jsonl"
        prompt_hash = JudgePrompt.parse(PROMPT).hash
        path.write_bytes(json_lines(*({"query": "A001", "model": SET_MODEL, "prompt": prompt_hash, "at": STAMP,
                                      **row} for row in rows)))
        return str(path)

    def test_offline_score_refuses_judgments_for_another_prompt(self):
        path = self.write_local_judgments({"item": ITEM, "grade": 0, "prompt": "0123456789ab"})
        out, err = self.local_score("--judgments", path, expected=1, line=answer("A001", ITEM))
        self.assertEqual(out, "")
        self.assertIn(f"expected judge {SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_offline_local_judgments_cannot_override_pool_grades(self):
        for judgment in ({"grade": 0}, {"grade": None, "unjudged": "not available"}):
            with self.subTest(judgment=judgment):
                path = self.write_local_judgments({"item": ITEM, **judgment})
                out, _ = self.local_score("--judgments", path, line=answer("A001", ITEM))
                self.assertIn("Opened items graded 2 or 3: 3 of 4 graded", out)
                self.assertIn("0 unjudged pairs", out)

    def test_offline_null_judgment_requires_a_reason(self):
        path = self.write_local_judgments({"item": EXTRA_A, "grade": None})
        _, err = self.local_score("--judgments", path, expected=1, line=answer("A001", EXTRA_A, ITEM))
        self.assertIn("judgments line 1: invalid judgment", err)

    def test_offline_null_judgment_is_reported(self):
        path = self.write_local_judgments({"query": self.held_id, "item": EXTRA_A, "grade": None,
                                           "unjudged": "item unavailable"})
        out, _ = self.local_score("--judgments", path, line=answer(self.held_id, EXTRA_A, ITEM))
        self.assertIn("0 judge calls; 1 unjudged pairs", out)
        self.assertIn("unjudged pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        self.assertIn("Part (a) whole: success@1 0.000", out)

    def test_offline_refusal_requires_one_string_reason_and_is_scored_as_zero(self):
        line = answer(self.held_id, EXTRA_A, ITEM)
        valid = {"query": self.held_id, "item": EXTRA_A, "grade": None, "refused": "finish_reason content_filter"}
        path = self.write_local_judgments(valid)
        out, _ = self.local_score("--judgments", path, line=line)
        self.assertIn("1 refused pairs", out)
        self.assertIn("refused pairs, held-out: 1", out)
        self.assertNotIn(f"{self.held_id} {EXTRA_A}", out)
        held_report = next(row for row in out.splitlines() if row.startswith("Part (a) held-out:"))
        self.assertIn("MRR@10 0.500", held_report)
        out, _ = self.local_score("--judgments", path, line=answer(self.held_id, ITEM))
        self.assertIn("0 refused pairs", out)
        for overrides in ({"refused": 1}, {"unjudged": "malformed answer"}, {"grade": 2}):
            with self.subTest(overrides=overrides):
                path = self.write_local_judgments(valid | overrides)
                _, err = self.local_score("--judgments", path, expected=1, line=line)
                self.assertIn("judgments line 1: invalid judgment", err)
        self.assertEqual(self.calls, [])

    def test_local_set_can_use_another_judges_stored_grades(self):
        judge = Judge(OTHER_MODEL, JudgePrompt.parse(PROMPT))
        self.put(judge.filename, json_lines(*(
            {"query": query.id, "item": key, "grade": 1, "model": judge.model, "prompt": judge.prompt.hash, "at": STAMP}
            for query in read_set(self.set_bytes(), ISSUE).queries for key in query.pool
        )))
        out, _ = self.local_score("--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL, line=answer("A001", ITEM))
        self.assertIn(f"Judge {judge.id}: 0 judge calls; 0 unjudged pairs", out)
        self.assertIn("Opened items graded 2 or 3: 0 of 4 graded", out)
        self.assertEqual(self.calls, [])

    def test_no_judge_rejects_second_judges_family_in_stored_sample(self):
        _, err = self.score("--no-judge", models=("gemini-2", "openai/gpt-4"),
                            expected=1, line=answer("A001", ITEM))
        self.assertIn(f"second judge {OTHER_MODEL} shares the openai family", err)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.written(), [])

    def test_grades_rank_eleven_after_owner_exclusion(self):
        removed = f"issue:{REFERENCE_SET_ISSUE}"
        top = [f"issue:ACME-{index}" for index in range(1, 12)]
        self.put("set-v1.jsonl.gz", data(agent(pool=dict.fromkeys(top[:9], 0)), meta={**header(), "judge_model": SET_MODEL}))
        self.put("judge2-sample-v1.jsonl", json_lines({"pair": f"A001|{ITEM}", "model": OTHER_MODEL, "score": 0}))
        self.score(line=answer("A001", removed, *top))
        self.assertEqual(len(self.calls), 1)
        self.assertIn("Issue ACME-10 ", self.calls[0]["messages"][1]["content"])

    def test_judging_uses_first_matched_document_block_across_score_groups(self):
        doc = f"/api/v1/artifacts/{DOC.split(':')[1]}"
        first = "First parcel block."
        filler = "x" * 2000
        last = "Later parcel block."
        self.routes.update({
            doc: {"name": "parcel.md", "project": "ACME"},
            doc + "/text": {"markdown": first + filler + last},
            doc + "/blocks": [{"id": "first", "from": 0, "to": len(first)},
                              {"id": "later", "from": len(first + filler), "to": len(first + filler + last)}],
        })
        line, other = answer("A001", DOC), answer("A001", DOC)
        line["results"][0]["block_id"] = "first"
        other["results"][0]["block_id"] = "later"
        other_path = self.directory / "other.gz"
        self.write_run(other_path, other)
        self.score("--run", f"other={other_path}", line=line)
        self.assertEqual(len(self.calls), 1)
        self.assertIn(first, self.calls[0]["messages"][1]["content"])
        self.assertNotIn(last, self.calls[0]["messages"][1]["content"])

    def test_retries_transient_http_without_printing_response_body(self):
        self.script.extend([(429, self.key), (200, '{"score": 3}')])
        out, _ = self.score("--gateway-url", self.url, line=answer("A001", EXTRA_A))
        self.assertIn("2 judge calls; 0 unjudged pairs", out)
        self.assertEqual(len(self.calls), 2)
        self.assertEqual(self.calls[0], self.calls[1])


class ItemTextTest(unittest.TestCase):
    def test_live_shapes_cuts_matched_block_and_caches(self):
        doc = f"/api/v1/artifacts/{DOC.split(':')[1]}"
        front, hit, back = "📦" * 2300, "Block with the parcel ETA", "z" * 2000
        text = front + hit + back
        start, end = len(front.encode()), len((front + hit).encode())
        item = "00000000-0000-0000-0000-000000000007"
        record = {"id": item, "issue_key": "ACME-1", "author": {"kind": "user"}, "body": "a" * 1500 + "b"}
        routes = {
            "/api/v1/issues/ACME-1": {"status": "done", "title": "Deliver a parcel", "primary_artifact_id": "primary"},
            "/api/v1/artifacts/primary/text": {"markdown": "p" * 2000 + "q"},
            doc: {"name": "parcel.md", "issue_key": "ACME-1"},
            doc + "/text": {"markdown": text},
            doc + "/blocks": [{"id": "hit", "from": start, "to": end}],
            f"/api/v1/comments/{item}": {"comment": record},
            f"/api/v1/messages/{item}": {"message": record},
            f"/api/v1/asks/{item}": {"ask": {**record, "state": "answered", "question": "When?",
                                          "options": [{"id": "noon", "label": "Noon", "description": "Plan A"}],
                                          "answer": {"selected": ["noon"], "text": "Noon works"}}},
        }
        cache = self.enterContext(tempfile.TemporaryDirectory())
        client = FixtureReads(routes)
        reads = ItemReads(client, cache)
        self.assertEqual(reads.text(ITEM), "Issue ACME-1 [done]: Deliver a parcel\nIts primary document (start):\n" + "p" * 2000)
        centered = reads.text(DOC, block_id="hit", snippet="parcel ETA")
        self.assertTrue(centered.startswith("Document parcel.md of issue ACME-1 [done]: Deliver a parcel\nSearch snippet: parcel ETA\n"))
        excerpt = centered.splitlines()[-1]
        self.assertEqual(len(excerpt), 1500)
        self.assertEqual(excerpt[750 - len(hit) // 2:750 - len(hit) // 2 + len(hit)], hit)
        self.assertEqual(reads.text(DOC).splitlines()[-1], front[:1500])
        for kind in ("comment", "message"):
            self.assertEqual(reads.text(f"{kind}:{item}"), f"{kind.capitalize()} on issue ACME-1 [done]: Deliver a parcel\n"
                             "Author kind: user\n" + "a" * 1500)
        self.assertEqual(reads.text(f"ask:{item}"), "Ask on issue ACME-1 [done]: Deliver a parcel\nState: answered\n"
                         "Question: When?\nOptions:\nnoon: Noon Plan A\nLatest answer: noon Noon works")
        closed = FixtureReads({})
        again = ItemReads(closed, cache)
        self.assertEqual(again.text(DOC, block_id="hit", snippet="second snippet").splitlines()[-1], excerpt)
        for key, block_id in ((ITEM, ""), (DOC, "hit"), *((f"{kind}:{item}", "")
                                                         for kind in ("comment", "message", "ask"))):
            with self.subTest(key=key):
                reads.metadata(key)
                metadata = hashlib.sha256(f"{client.base}\nmetadata\n{key}".encode()).hexdigest()
                judge_text = hashlib.sha256(f"{client.base}\njudge-text\n{key}\n{block_id}".encode()).hexdigest()
                files = {path.stem for path in Path(cache).glob("*.json")}
                self.assertIn(metadata, files, f"{key}: no metadata cache entry")
                self.assertIn(judge_text, files, f"{key}: no judge text cache entry")
                self.assertEqual(json.loads((Path(cache) / f"{metadata}.json").read_text())["owner"], "ACME-1")
                self.assertTrue(json.loads((Path(cache) / f"{judge_text}.json").read_text()))
        self.assertEqual(closed.paths, [])

    def test_document_with_null_blocks_uses_the_start_of_the_document(self):
        doc = f"/api/v1/artifacts/{DOC.split(':')[1]}"
        front = "📦" * 1500
        client = FixtureReads({
            doc: {"name": "parcel.md", "project": "ACME"},
            doc + "/text": {"markdown": front + "later text"},
            doc + "/blocks": None,
        })
        reads = ItemReads(client, self.enterContext(tempfile.TemporaryDirectory()))
        self.assertEqual(reads.text(DOC, block_id="hit").splitlines()[-1], front)

    def test_message_hit_reads_the_matching_reply(self):
        root_id = "00000000-0000-0000-0000-000000000006"
        reply_id = "00000000-0000-0000-0000-000000000007"
        missing_id = "00000000-0000-0000-0000-000000000008"
        root = {"id": root_id, "created_at": STAMP, "author": {"kind": "user"}, "body": "Root parcel message"}
        reply_stamp = "2026-01-02T00:00:00Z"
        reply = {"id": reply_id, "created_at": reply_stamp, "author": {"kind": "session"}, "body": "Reply about the parcel"}
        thread = {"message": root, "replies": [reply]}
        client = FixtureReads({f"/api/v1/messages/{item}": thread for item in (root_id, reply_id, missing_id)})
        reads = ItemReads(client, self.enterContext(tempfile.TemporaryDirectory()))
        self.assertEqual(reads.created_at(f"message:{reply_id}").isoformat(), "2026-01-02T00:00:00+00:00")
        self.assertEqual(reads.text(f"message:{reply_id}"), "Message\nAuthor kind: session\nReply about the parcel")
        with self.assertRaisesRegex(SetRefused, f"message:{missing_id}"):
            reads.metadata(f"message:{missing_id}")

    def test_ask_option_without_id_keeps_its_label_and_description(self):
        item = "00000000-0000-0000-0000-000000000007"
        client = FixtureReads({f"/api/v1/asks/{item}": {
            "ask": {"state": "open", "question": "When?", "options": [
                {"label": "Noon", "description": "Plan A"}, {"id": "evening", "label": "Evening"},
            ]},
        }})
        reads = ItemReads(client, self.enterContext(tempfile.TemporaryDirectory()))
        self.assertEqual(reads.text(f"ask:{item}"), "Ask\nState: open\nQuestion: When?\n"
                         "Options:\nNoon Plan A\nevening: Evening\nLatest answer:")

    def test_unreachable_item_uses_the_seeded_text(self):
        cache = self.enterContext(tempfile.TemporaryDirectory())
        reads = ItemReads(FixtureReads({}), cache, {DOC: {"owner": "ACME-1", "text": "Seeded parcel notes."}})
        self.assertEqual(reads.text(DOC, block_id="hit"), "Seeded parcel notes.")
        self.assertIsNone(reads.text(ITEM))


class GatewayDownTest(unittest.TestCase):
    """A gateway that keeps failing stops the run, and the grades it made are kept."""

    def setUp(self):
        self.down = True
        self.unauthorized = False
        self.truncate_once = False
        self.users = []
        test = self

        class Gateway(BaseHTTPRequestHandler):
            def do_POST(self):
                user = json.loads(self.rfile.read(int(self.headers["Content-Length"])))["messages"][1]["content"]
                test.users.append(user)
                if test.unauthorized:
                    self.send_response(401)
                    self.end_headers()
                    return
                if test.truncate_once:
                    test.truncate_once = False
                    self.send_response(200)
                    self.send_header("Content-Length", "100")
                    self.end_headers()
                    self.wfile.write(b'{"choices": [')
                    self.close_connection = True
                    return
                up = not test.down or EXTRA_A in user
                body = json.dumps({"choices": [{"message": {"content": '{"score": 2}'}}]}) if up else "{}"
                self.send_response(200 if up else 503)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(body.encode())

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Gateway)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.written = []
        self.stored = b""
        self.enterContext(unittest.mock.patch.object(quality_judge, "_GATEWAY_WAITS", (0, 0)))
        self.enterContext(unittest.mock.patch.object(quality_judge, "write_artifact", self.write))
        self.token_file = Path(self.enterContext(tempfile.TemporaryDirectory())) / "token"
        self.token_file.write_text("sentinel-key", encoding="utf-8")
        self.enterContext(unittest.mock.patch.dict(os.environ, {"no_proxy": "127.0.0.1"}))

    def write(self, issue, name, path, **_):
        self.stored = Path(path).read_bytes()
        self.written.append([json.loads(line) for line in self.stored.splitlines()])

    def grade(self, items=(EXTRA_A, EXTRA_B), workers=1, keep_dir=None):
        test = self

        class Artifacts:
            issue = ISSUE

            def read_judgments(self, name):
                return test.stored, None

        class Items:
            def text(self, key, block_id=None, snippet=None):
                return f"Parcel record {key}"

        query_set = read_set(data(agent()), ISSUE)
        candidates = {("A001", item): None for item in items}
        gateway = quality_judge._gateway_settings(self.url, str(self.token_file))
        judge = Judge(SET_MODEL, JudgePrompt.parse(PROMPT))
        store = quality_judge.IssueJudgments(Artifacts())
        if keep_dir is not None:
            store = quality_judge.KeptJudgments(store, keep_dir)
        inputs = quality_judge._judgment_input(judge, store, b"")
        return quality_judge._grade(judge, store, Items(),
                                    {query.id: query for query in query_set.queries}, candidates, {},
                                    gateway, workers, inputs=inputs)

    def test_a_call_that_fails_ends_the_run_with_its_error_while_other_calls_wait(self):
        # The gateway refuses every call. The run must not wait for the cancelled calls.
        self.unauthorized = True
        outcome = []

        def run():
            try:
                self.grade(items=[f"issue:ACME-{number}" for number in range(10, 20)], workers=2)
            except ScoreRefused as error:
                outcome.append(str(error))

        worker = threading.Thread(target=run, daemon=True)
        worker.start()
        worker.join(timeout=10)
        self.assertFalse(worker.is_alive(), "the judging run did not end after its first call failed")
        self.assertEqual(outcome, ["judge gateway HTTP 401"])
        self.assertEqual(self.written, [])

    def test_a_gateway_that_stays_down_stops_the_run_after_writing_the_grades_made(self):
        with self.assertRaises(ScoreRefused) as stopped:
            self.grade()
        self.assertIn("judge gateway HTTP 503; 1 grades written", str(stopped.exception))
        [rows] = self.written
        self.assertEqual([(row["item"], row["grade"]) for row in rows], [(EXTRA_A, 2)])
        # The failing pair was tried once and again after each of the two waits, never marked unjudged.
        self.assertEqual(sum(EXTRA_B in user for user in self.users), 3)

        self.down, self.users = False, []
        grades, calls, unjudged, refused = self.grade()
        self.assertEqual(calls, 1)
        self.assertEqual([EXTRA_B in user for user in self.users], [True])
        self.assertEqual((grades["A001", EXTRA_A], grades["A001", EXTRA_B], unjudged), (2, 2, {}))
        self.assertEqual(refused, {})

    def test_a_gateway_down_from_the_first_call_refuses_with_its_error_whether_grades_are_published_or_kept(self):
        # A full outage grades nothing. The run still ends with the gateway's error and names where
        # grades go, both when it publishes them and when it keeps them (score --no-save).
        keep = Path(self.enterContext(tempfile.TemporaryDirectory())) / "kept"
        judge = Judge(SET_MODEL, JudgePrompt.parse(PROMPT))
        for mode, keep_dir, target in (("publish", None, judge.filename), ("keep", keep, keep / judge.filename)):
            with self.subTest(mode=mode):
                with self.assertRaises(ScoreRefused) as stopped:
                    self.grade(items=(EXTRA_B,), keep_dir=keep_dir)
                self.assertEqual(str(stopped.exception), f"judge gateway HTTP 503; 0 grades written to {target}")
                self.assertEqual(self.written, [])
                self.assertFalse(keep.exists())

    def test_truncated_gateway_answer_is_waited_out_and_graded(self):
        self.down, self.truncate_once = False, True
        with unittest.mock.patch.object(quality_judge, "_GATEWAY_WAITS", (0.125,)), \
                unittest.mock.patch.object(quality_judge.time, "sleep") as wait:
            grades, calls, unjudged, refused = self.grade()
        wait.assert_called_once_with(0.125)
        self.assertEqual(calls, 3)
        self.assertEqual(grades, {("A001", EXTRA_A): 2, ("A001", EXTRA_B): 2})
        self.assertEqual(unjudged, {})
        self.assertEqual(refused, {})


class KeptJudgmentsTest(unittest.TestCase):
    """score --no-save keeps its new grades in the cache and reads them back with the published ones."""

    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.judge = Judge(SET_MODEL, JudgePrompt.parse(PROMPT))

    def row(self, item, grade, **reason):
        return {"query": "A001", "item": item, "grade": grade, **reason, "model": self.judge.model,
                "prompt": self.judge.prompt.hash, "at": STAMP}

    def test_a_published_grade_wins_over_a_kept_one_unless_only_the_kept_row_answers(self):
        # A saving run, gate, production and outcome never read the cache: they grade again and
        # publish. A later --no-save run must score with those published grades, as they would.
        published = json_lines(self.row(EXTRA_A, 3), self.row(EXTRA_B, 2),
                               self.row(ITEM, None, unjudged="item unavailable"))
        (self.directory / self.judge.filename).write_bytes(json_lines(
            self.row(EXTRA_A, 1), self.row(EXTRA_B, None, unjudged="item unavailable"), self.row(ITEM, 0)))

        class Artifacts:
            def read_judgments(self, name):
                return published, "sha256:published"

        store = quality_judge.KeptJudgments(quality_judge.IssueJudgments(Artifacts()), self.directory)
        saved, token = store.read(self.judge)
        self.assertEqual({item: saved["A001", item] for item in (EXTRA_A, EXTRA_B, ITEM)},
                         {EXTRA_A: self.row(EXTRA_A, 3), EXTRA_B: self.row(EXTRA_B, 2), ITEM: self.row(ITEM, 0)})
        self.assertEqual(token, "sha256:published")

    def test_a_write_cut_off_part_way_leaves_the_previous_file_whole(self):
        # A torn line would make every later --no-save run refuse the kept file.
        path = self.directory / self.judge.filename
        quality_judge._write_judgments(path, {EXTRA_A: self.row(EXTRA_A, 3), EXTRA_B: self.row(EXTRA_B, 2)})
        before = path.read_bytes()
        with self.assertRaises(TypeError):
            quality_judge._write_judgments(path, {EXTRA_A: self.row(EXTRA_A, 1),
                                                  EXTRA_B: {**self.row(EXTRA_B, 0), "at": object()}})
        self.assertEqual(path.read_bytes(), before)
        self.assertEqual(list(self.directory.iterdir()), [path])



if __name__ == "__main__":
    unittest.main()
