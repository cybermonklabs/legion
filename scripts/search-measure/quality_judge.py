"""Fill the relevance prompt, obtain grades, and keep them with the set."""

import hashlib
import http.client
import json
import os
import random
import re
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import dataclass, field, replace
from datetime import datetime, timezone
from functools import cached_property
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, build_opener

from dispatch_read import NoRedirect, SEARCH_USER_AGENT
from quality_dispatch import write_artifact
from quality_run import read_search_token, standing_request, valid_server_url
from quality_score import TOP, ScoreRefused, merge_candidate, weighted_kappa
from quality_output import (OutputRefused, PublicOutput, choice, fields, message, model as public_model, phrase,
                            prompt_hash, token as output_token)
from quality_set import (REFERENCE_SET_ISSUE, Diagnostic, checked_item_key, diagnostic_id, diagnostic_item_key, item_key,
                         jsonl_object_lines, with_diagnostics)

DEFAULT_TOKEN_FILE = "/var/run/operator/token"
DEFAULT_WORKERS = 4
SECOND_JUDGE = "openai/gpt-6.2-sol"
OPENAI_SECOND_JUDGE = "claude-opus-5-6"
LEFT_OUT = "left out by rule"






_REFERENCE_PROMPT_HASH = "6288ad93f06f"

_REFERENCE_JUDGE_MODEL = "claude-opus-5-5"
_FIELDS = re.compile(r"\{(query|project|context|item_text)\}")

_GATEWAY_WAITS = (2, 5, 15, 30, 60, 120, 240)

_MAX_TOKENS = 4096


class GatewayUnavailable(Exception):
    """The gateway kept refusing or failing a call through every wait."""


_FAMILIES = (
    ("google", ("gemini", "text-embedding-0", "gecko")),
    ("openai", ("gpt", "o1", "o3", "o4", "text-embedding")),
    ("anthropic", ("claude",)),
    ("amazon", ("titan", "nova")),
    ("cohere", ("cohere", "embed-")),
    ("voyage", ("voyage",)),
    ("alibaba", ("qwen",)),
    ("moonshot", ("kimi",)),
)
_FAMILY_NAMES = {family for family, _ in _FAMILIES}


def model_family(model):
    if re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*(/[A-Za-z0-9][A-Za-z0-9_.-]*)?(?::[0-9]+)?", model):
        name = model.lower()
        if "/" in name:
            prefix, name = name.split("/", 1)
            if prefix in _FAMILY_NAMES:
                return prefix
            if prefix == "bedrock":
                if name.startswith(("us.", "eu.", "apac.")):
                    name = name.split(".", 1)[1]
                provider, dot, _ = name.partition(".")
                if dot:
                    for family, prefixes in _FAMILIES:
                        if provider == family or provider in prefixes:
                            return family
                raise ScoreRefused(f"unknown Bedrock provider in model name: {model}")
            if prefix != "vertex_ai":
                raise ScoreRefused(f"unknown model route: {prefix} in {model}")
        for family, prefixes in _FAMILIES:
            if name.startswith(prefixes):
                return family
    raise ScoreRefused(f"unknown model name: {model}")


def parse_models_under_test(models_under_test, *, blind_gate=False):
    """Validate the model selection before either judge is known."""
    models = tuple(models_under_test or ())
    if not models:
        reason = "specify --model-under-test at least once. Use --model-under-test none if testing no model."
        raise with_diagnostics(ScoreRefused(reason), Diagnostic("models", reason))
    if "none" in models:
        if any(model != "none" for model in models):
            reason = "do not combine --model-under-test none with a model name"
            raise with_diagnostics(ScoreRefused(reason), Diagnostic("models", reason))
        return ()
    for position, model in enumerate(models, 1):
        try:
            model_family(model)
        except ScoreRefused as error:
            raise with_diagnostics(error, Diagnostic("--model-under-test", "unknown model or route", row=position),
                                   blind=blind_gate) from None
    return models


def _default_second_judge(family):
    return OPENAI_SECOND_JUDGE if family == "openai" else SECOND_JUDGE


def _checked_second_judge(judge_model, models, second_model, *, from_sample=False):
    family = model_family(judge_model)
    tested_families = {model_family(model) for model in models}
    if family in tested_families:
        raise with_diagnostics(
            ScoreRefused(f"judge {judge_model} shares the {family} family with a model under test"),
            Diagnostic("--judge-model", "judge shares a family with a model under test"))
    if second_model is None:
        second_model = _default_second_judge(family)
    second_family = model_family(second_model)
    if second_family == family:
        if from_sample:
            raise ScoreRefused(f"stored second judge {second_model} shares the {family} family with judge {judge_model}. "
                               "Use --second-judge to name a judge from another family.")
        raise ScoreRefused(f"second judge {second_model} shares the {family} family with judge {judge_model}")
    if second_family in tested_families:
        raise with_diagnostics(
            ScoreRefused(f"second judge {second_model} shares the {second_family} family with a model under test"),
            Diagnostic("--second-judge", "judge shares a family with a model under test"))
    return second_model


def add_judge_arguments(parser):
    parser.add_argument("--judge-model", help="use this model instead of the set's judge")
    parser.add_argument("--second-judge", metavar="MODEL", help="use this model instead of the sample's second judge")
    parser.add_argument("--judge-prompt", metavar="NAME",
                        help="prompt document on the set's issue (default: the document in the set header)")
    parser.add_argument("--model-under-test", action="append", metavar="MODEL",
                        help="required: repeat for each model under test, or use none when testing no model")
    parser.add_argument("--gateway-url", help="default: ANTHROPIC_BASE_URL")
    parser.add_argument("--gateway-token-file", metavar="PATH", help=f"default: {DEFAULT_TOKEN_FILE}")
    parser.add_argument("--judge-workers", type=int, default=DEFAULT_WORKERS)
    parser.add_argument("--no-judge", action="store_true", help="score known grades only, without calling the gateway")
    parser.add_argument("--left-out-items", type=Path, metavar="PATH",
                        help="file of item keys, one per line, whose text is sent to no model; a pair of such an "
                             f"item that has no grade stays ungraded, '{LEFT_OUT}', and scores as a miss")
    parser.add_argument("--asked-items", type=Path, metavar="PATH",
                        help="with --left-out-items: file of the item keys that the check which made the list was "
                             "asked about; an item not in it is left out too")


def read_left_out(path, asked_path=None):
    """The keys of a --left-out-items file and of its --asked-items file, or (None, None) without a list."""
    if path is None:
        if asked_path is not None:
            raise with_diagnostics(ScoreRefused("--asked-items needs --left-out-items"),
                                   Diagnostic("--asked-items", "needs --left-out-items"))
        return None, None
    left_out = _item_keys(path, "--left-out-items")
    if asked_path is None:
        raise with_diagnostics(ScoreRefused("--left-out-items needs --asked-items"),
                               Diagnostic("--left-out-items", "needs --asked-items"))
    asked = _item_keys(asked_path, "--asked-items")
    if not left_out <= asked:
        raise with_diagnostics(ScoreRefused("--left-out-items names an item that was not asked"),
                               Diagnostic("--left-out-items", "names an item that was not asked"))
    return left_out, asked


def _item_keys(path, option):
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeError) as error:
        raise with_diagnostics(ScoreRefused(f"{option}: cannot read {path}: {error.__class__.__name__}"),
                               Diagnostic(option, "cannot read the file")) from None
    keys = set()
    for number, line in enumerate(lines, 1):
        if not line.strip():
            continue
        try:
            keys.add(str(checked_item_key(line.strip())))
        except OutputRefused:
            raise with_diagnostics(ScoreRefused(f"{option} line {number}: expected an item key"),
                                   Diagnostic(option, "expected an item key", row=number)) from None
    return frozenset(keys)


def _withheld(items, key, left_out, asked):
    """Why no text of key may go to a model under left_out and asked, or None."""
    if left_out is None:
        return None
    if _normal_key(key) in left_out or _normal_key(key) not in asked:
        return LEFT_OUT
    sources = items.text_sources(key)
    if sources is None:
        return "item unavailable"
    return LEFT_OUT if any(_normal_key(source) in left_out for source in sources) else None


def _with_ask_documents(items, left_out):
    """left_out and the document of each listed ask: a document's text holds its asks."""
    documents = {items.holding_document(key) for key in left_out if key.startswith("ask:")} - {None}
    return left_out | {_normal_key(key) for key in documents} - {None}


def _normal_key(key):
    try:
        return str(checked_item_key(key))
    except OutputRefused:
        return None


@dataclass(frozen=True)
class JudgePrompt:
    system: str
    user: str

    @classmethod
    def parse(cls, markdown):
        def block(heading):
            match = re.search(rf"^## {heading}[ \t]*\n(?:[ \t]*\n)*```[^\n]*\n(.*?)\n```[ \t]*$",
                              markdown, re.MULTILINE | re.DOTALL)
            if not match or not match[1]:
                raise ScoreRefused(f"judge prompt: expected a fenced block under ## {heading}")
            return match[1]

        prompt = cls(block("System"), block("User"))
        if set(_FIELDS.findall(prompt.user)) != {"query", "project", "context", "item_text"}:
            raise ScoreRefused("judge prompt: the User block must contain query, project, context and item_text slots")
        return prompt

    @cached_property
    def hash(self):


        text = json.dumps([self.system, self.user]) if "\n" in self.system else f"{self.system}\n{self.user}"
        return hashlib.sha256(text.encode()).hexdigest()[:12]

    def fill(self, query, item_text):
        fields = {"query": query.text, "project": query.filters.get("project") or "none",
                  "context": query.context_text(), "item_text": item_text}
        return _FIELDS.sub(lambda match: fields[match[1]], self.user)


def is_set_judge(issue, meta, model, prompt, header_prompt=None) -> bool:
    """Return whether this model and prompt match the set's judge."""
    if issue == REFERENCE_SET_ISSUE:
        return model == _REFERENCE_JUDGE_MODEL and prompt is not None and prompt.hash == _REFERENCE_PROMPT_HASH
    return model == meta["judge_model"] and (
        prompt is None or (header_prompt is not None and prompt.hash == header_prompt.hash))


@dataclass(frozen=True)
class Judge:
    model: str
    prompt: JudgePrompt

    @property
    def id(self):
        return f"{self.model}@{self.prompt.hash}"

    @property
    def filename(self):
        return f"judgments-{self.model.replace('/', '-')}-{self.prompt.hash}.jsonl"


def load_prompt(artifacts, name):
    markdown = artifacts.read_document(name)
    try:
        return JudgePrompt.parse(markdown)
    except ScoreRefused as error:
        raise ScoreRefused(f"{name}: {error}") from error


def pool_grades(query_set):
    return {(query.id, key): grade for query in query_set.queries for key, grade in query.pool.items()}


def _jsonl(data, label, *, source):
    return jsonl_object_lines(data.splitlines(), label, ScoreRefused, source=source)


def _row_error(source, row, problem, *, legacy=None, query_id=None):
    return with_diagnostics(ScoreRefused(legacy or f"{source} line {row}: {problem}"),
                            Diagnostic(source, problem, row=row, query_id=query_id))


def sample_grades(data, *, query_set=None, blind_gate=False):
    model, grades = None, {}
    known_queries = ({query.id for query in query_set.queries} | query_set.excluded_query_ids
                     if query_set is not None and query_set.half == "tuning" else None)
    for number, row in _jsonl(data or b"", "sample", source="sample"):
        pair, score, current_model = row.get("pair"), row.get("score"), row.get("model")
        qid, sep, key = pair.partition("|") if isinstance(pair, str) else ("", "", "")
        if not (qid and sep and key):
            raise _row_error("sample", number, "expected a query id and item key in pair")
        if known_queries is not None and qid not in known_queries:
            display_id = diagnostic_id(qid, blind_gate=blind_gate)
            raise _row_error("sample", number, "query not in the set", query_id=qid,
                             legacy=f"sample line {number}: query {display_id} not in the set")
        if query_set is not None and not query_set.keeps_query(qid):

            if not isinstance(current_model, str) or not current_model or model not in (None, current_model):
                raise _row_error("sample", number, "expected the same second judge model for every pair")
            model = current_model
            continue
        if type(score) is not int or not 0 <= score <= 3:
            raise _row_error("sample", number, "expected an integer score from 0 to 3")
        if not isinstance(current_model, str) or not current_model or model not in (None, current_model):
            raise _row_error("sample", number, "expected the same second judge model for every pair")
        if (qid, key) in grades:
            display_id = diagnostic_id(qid, blind_gate=blind_gate)
            raise _row_error("sample", number, "duplicate sample pair", query_id=qid,
                             legacy=f"sample line {number}: duplicate {display_id}|{key}")
        model = current_model
        grades[qid, key] = score
    return model, grades


def kappa_text(first, second):
    pairs = [(first[pair], grade) for pair, grade in second.items()
             if grade is not None and first.get(pair) is not None]
    kappa = weighted_kappa([left for left, _ in pairs], [right for _, right in pairs])
    value = phrase("n/a") if kappa is None else message("{:.3f}", kappa)
    return message("linear weighted kappa {} over {} pairs", value, len(pairs))


def _read_judgments(data, model, prompt_hash, *, label="judgments", blind_gate=False):
    judgments = {}
    for number, row in _jsonl(data, label, source="judgments"):
        qid, key, grade = row.get("query"), row.get("item"), row.get("grade")
        reasons = [row[name] for name in ("unjudged", "refused") if name in row]
        if (not isinstance(qid, str) or not qid or not isinstance(key, str) or not key
                or not isinstance(row.get("at"), str) or "grade" not in row
                or (grade is None and (len(reasons) != 1 or not isinstance(reasons[0], str)))
                or (grade is not None and (reasons or type(grade) is not int or not 0 <= grade <= 3))):
            raise _row_error("judgments", number, "invalid judgment",
                             legacy=f"{label} line {number}: invalid judgment")
        if row.get("model") != model or row.get("prompt") != prompt_hash:
            raise _row_error("judgments", number, "judge model or prompt hash does not match",
                             legacy=f"{label} line {number}: expected judge {model}@{prompt_hash}")
        if (qid, key) in judgments:
            display_id = diagnostic_id(qid, blind_gate=blind_gate)
            raise _row_error("judgments", number, "duplicate judgment", query_id=qid,
                             legacy=f"{label} line {number}: duplicate {display_id} {key}")
        judgments[qid, key] = row
    return judgments


def _answered(row):
    return row["grade"] is not None or "refused" in row


def _merge_judgments(local, saved):

    return local | {pair: row for pair, row in saved.items()
                    if _answered(row) or pair not in local or not _answered(local[pair])}


def _judgment_grades(rows, stored):
    return {pair: 0 if "refused" in row else row["grade"] for pair, row in rows.items()} | stored


def _pair_reasons(rows, pairs, stored, model, field):
    return {(model, *pair): rows[pair][field] for pair in pairs
            if pair not in stored and pair in rows and field in rows[pair]}


def _score_answer(choice):
    content = choice["message"]["content"]
    if not isinstance(content, str):
        raise ValueError("expected text")
    decoder = json.JSONDecoder()
    for start in re.finditer(r"\{", content):
        try:
            obj, _ = decoder.raw_decode(content, start.start())
        except json.JSONDecodeError:
            continue
        score = obj.get("score")
        if type(score) is int and 0 <= score <= 3:
            return score
        break
    raise ValueError("expected an integer score from 0 to 3")


@dataclass(frozen=True)
class _Gateway:
    url: str
    token_file: str

    def token(self):
        """Read the token at each call: the pod's projected token is replaced before it expires."""
        return read_search_token(self.token_file, "--gateway-token-file")


def _gateway_settings(gateway_url, token_file):
    url = gateway_url or os.environ.get("ANTHROPIC_BASE_URL", "")
    if not valid_server_url(url):
        raise ScoreRefused("give an HTTP(S) gateway URL with --gateway-url or ANTHROPIC_BASE_URL")
    gateway = _Gateway(url, token_file or DEFAULT_TOKEN_FILE)
    gateway.token()
    return gateway


def _write_judgments(path, judgments):
    """Write the file whole or not at all: a write cut off part way leaves the previous file as it was."""
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            for row in judgments.values():
                stream.write(json.dumps(row) + "\n")
            stream.close()
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)


class IssueJudgments:
    """Each judge's grades on the set's issue: read with the file's token, written as a new version."""

    def __init__(self, artifacts, *, blind_gate=False):
        self.artifacts = artifacts
        self.blind_gate = blind_gate

    def read(self, judge):
        data, token = self.artifacts.read_judgments(judge.filename)
        grades = _read_judgments(data, judge.model, judge.prompt.hash, label=judge.filename,
                                 blind_gate=self.blind_gate)
        return grades, token

    def target(self, judge):
        return judge.filename

    def write(self, judge, judgments, token, graded):
        if self.blind_gate:
            for row in judgments.values():
                output_token(row["query"], "judgment query id", "query_id")
                checked_item_key(row["item"])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / judge.filename
            _write_judgments(path, judgments)
            options = {"quiet": True} if self.blind_gate else {}
            write_artifact(self.artifacts.issue, judge.filename, path, token=token, **options)


class KeptJudgments:
    """For a run that uploads nothing (score --no-save): new grades are kept in directory under each judge's
    file name and read back with the issue's grades, so the next such run grades only what is still ungraded."""

    def __init__(self, issue, directory):
        self.issue = issue
        self.directory = directory

    def read(self, judge):
        saved, token = self.issue.read(judge)
        path = self.target(judge)
        if path.is_file():
            kept = _read_judgments(path.read_bytes(), judge.model, judge.prompt.hash, label=str(path))


            saved = _merge_judgments(kept, saved)
        return saved, token

    def target(self, judge):
        return self.directory / judge.filename

    def write(self, judge, judgments, token, graded):
        self.directory.mkdir(parents=True, exist_ok=True)
        _write_judgments(self.target(judge), judgments)
        if self.issue.blind_gate:
            PublicOutput(print).line(message("Kept {} new grades locally; nothing uploaded (--no-save)", graded))
        else:
            print(f"Kept {graded} new grades in {self.target(judge)}; nothing uploaded (--no-save)")


@dataclass(frozen=True)
class JudgingSetup:
    model: str
    set_judge: bool
    second_model: str
    sample: dict | None
    second_uses_pool: bool
    prompt: JudgePrompt | None
    gateway: _Gateway | None
    workers: int

    store: IssueJudgments | KeptJudgments = field(repr=False)
    inputs: dict | None = field(default=None, repr=False)
    blind_gate: bool = False
    left_out: frozenset | None = None
    asked: frozenset | None = None


def _known_judge(value, field):
    try:
        return public_model(value, field)
    except OutputRefused as error:
        raise with_diagnostics(error, Diagnostic(field, "expected a known judge model")) from None


def check_judging(query_set, artifacts, *, judge_model=None, judge_prompt=None, second_judge=None, models_under_test,
                  no_judge=False, gateway_url=None, gateway_token_file=None, workers=DEFAULT_WORKERS,
                  sample_data=None, set_issue=None, blind_gate=False, left_out=None, asked=None):
    """Resolve judging before a search, item read, or write.

    models_under_test is the tuple from parse_models_under_test.
    Pass artifacts=None only for promptless scoring with no_judge=True.
    Pass set_issue to identify the set when artifacts is None.
    Pass sample_data for a local sample or a Dispatch sample with no published prompt.
    Pass left_out and asked, the keys of read_left_out, for the items whose text is sent to no model.
    """
    meta = query_set.meta
    issue = artifacts.issue if artifacts is not None else set_issue
    set_model = meta["judge_model"]
    model = set_model if judge_model is None else judge_model
    if blind_gate:
        _known_judge(set_model, "set judge")
        _known_judge(model, "--judge-model")
        if second_judge is not None:
            _known_judge(second_judge, "--second-judge")
    set_prompt = meta["judge_prompt"]
    if blind_gate:
        prompt_hash(meta.get("judge_prompt_hash"))
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*\.md", set_prompt):
            reason = "expected a Markdown document basename"
            raise with_diagnostics(ScoreRefused(reason), Diagnostic("judge_prompt", reason))
    prompt_name = set_prompt if judge_prompt is None else judge_prompt
    if artifacts is None and prompt_name != set_prompt:
        raise ScoreRefused(f"cannot use judge prompt {prompt_name!r} without the set's artifacts")
    if no_judge and artifacts is None and not is_set_judge(issue, meta, model, None):
        raise ScoreRefused("--no-judge without the set's prompt requires the set's judge")
    if workers < 1:
        raise ScoreRefused("--judge-workers must be positive")
    prompt = load_prompt(artifacts, prompt_name) if artifacts is not None else None
    if sample_data is None and artifacts is not None:
        sample_data = artifacts.read_sample(query_set)
    sample_model, sample = sample_grades(sample_data, query_set=query_set, blind_gate=blind_gate)
    from_sample = second_judge is None and sample_model is not None
    if blind_gate and from_sample:
        _known_judge(sample_model, "stored second judge")
    second_model = _checked_second_judge(model, models_under_test, sample_model if from_sample else second_judge,
                                        from_sample=from_sample)
    header_prompt = None
    if prompt_name == set_prompt:
        header_prompt = prompt
    elif (artifacts is not None and issue != REFERENCE_SET_ISSUE
          and set_model in (model, second_model) and set_prompt in artifacts.documents):
        header_prompt = load_prompt(artifacts, set_prompt)
    set_judge = is_set_judge(issue, meta, model, prompt, header_prompt)
    second_uses_pool = is_set_judge(issue, meta, second_model, prompt, header_prompt)
    sample = _selected_pairs(query_set, sample) if set_judge and second_model == sample_model else None
    gateway = None if no_judge else _gateway_settings(gateway_url, gateway_token_file)
    return JudgingSetup(model, set_judge, second_model, sample, second_uses_pool, prompt, gateway, workers,
                        IssueJudgments(artifacts, blind_gate=blind_gate), blind_gate=blind_gate, left_out=left_out,
                        asked=asked)


def _gateway_grade(judge, user, gateway_url, key):
    payload = json.dumps({"model": judge.model, "max_tokens": _MAX_TOKENS, "messages": [
        {"role": "system", "content": judge.prompt.system}, {"role": "user", "content": user},
    ]}).encode()
    request = Request(gateway_url.rstrip("/") + "/v1/chat/completions", data=payload, method="POST",
                      headers={"Authorization": "Bearer " + key, "Content-Type": "application/json",
                               "User-Agent": SEARCH_USER_AGENT})
    opener = build_opener(NoRedirect())
    calls = 0
    retried_malformed = False
    waits = iter(_GATEWAY_WAITS)
    while True:
        calls += 1
        try:
            with opener.open(request, timeout=120) as response:
                answer = json.load(response)["choices"][0]
                if isinstance(answer, dict) and answer.get("finish_reason") == "content_filter":
                    return {"grade": None, "refused": "finish_reason content_filter"}, calls
                return {"grade": _score_answer(answer)}, calls
        except HTTPError as error:
            status = error.code
            error.close()
            if not (status == 429 or 500 <= status <= 599):
                raise ScoreRefused(f"judge gateway HTTP {status}") from None
            failure = f"judge gateway HTTP {status}"
        except (OSError, http.client.HTTPException) as error:
            failure = f"could not reach the judge gateway ({type(error).__name__})"
        except (ValueError, TypeError, IndexError, KeyError, RecursionError):

            if retried_malformed:
                return {"grade": None, "unjudged": "malformed answer"}, calls
            retried_malformed = True
            continue



        wait = next(waits, None)
        if wait is None:
            raise GatewayUnavailable(failure)
        time.sleep(wait)


@dataclass(frozen=True)
class JudgingResult:
    judge_id: str
    grades: dict
    calls: int
    unjudged: dict
    refused: dict
    second_model: str
    agreement: str
    agreement_pairs: frozenset[tuple[str, str]] = field(default_factory=frozenset, repr=False)
    listed: int | None = None

    def public_id(self):
        model_name, _, digest = self.judge_id.partition("@")
        return message("{}@{}", public_model(model_name), prompt_hash(digest))

    def public_stats(self, query_set):
        query_ids = {query.id for query in query_set.queries}
        return fields(calls=self.calls,
                      unjudged=sum(qid in query_ids for _, qid, _ in self.unjudged),
                      refused=sum(qid in query_ids for _, qid, _ in self.refused),
                      second_model=public_model(self.second_model, "--second-judge"), agreement=self.agreement)

    def report(self, query_set, *, production=False):
        query_ids = {query.id for query in query_set.queries}
        reasons = {
            label: {pair: reason for pair, reason in rows.items() if pair[1] in query_ids}
            for label, rows in (("unjudged", self.unjudged), ("refused", self.refused))
        }
        if query_set.version >= 3:
            out = PublicOutput(print)
            out.line(message("Judge {}: {} judge calls; {} unjudged pairs; {} refused pairs",
                             self.public_id(), self.calls,
                             len(reasons["unjudged"]), len(reasons["refused"])))
            if self.listed is not None:
                out.line(message("  left out by rule: {} pairs, {} items listed",
                                 sum(reason == LEFT_OUT for reason in reasons["unjudged"].values()), self.listed))
            tuning = {query.id for query in query_set.queries if not query.held_out}
            for category, rows in reasons.items():
                label = choice(category, ("unjudged", "refused"), "judgment result")
                pairs = [(qid, key, judge) for judge, qid, key in rows if qid in tuning]
                if query_set.half == "all":
                    out.line(message("  {} pairs, held-out: {}", label, len(rows) - len(pairs)))
                out.line(message("  {} pairs, tuning: {}", label, len(pairs)))
                for qid, key, judge in sorted(pairs):
                    item = diagnostic_item_key(key)
                    out.line(message("  {} tuning pair {}|{} ({})", label,
                                     diagnostic_id(qid, blind_gate=True, query_ids=tuning),
                                     item, public_model(judge)))
            out.line(message("second judge {}: {}", public_model(self.second_model, "--second-judge"), self.agreement))
            return
        print(f"Judge {self.judge_id}: {self.calls} judge calls; "
              f"{len(reasons['unjudged'])} unjudged pairs; {len(reasons['refused'])} refused pairs")
        if self.listed is not None:
            print(f"  left out by rule: {sum(reason == LEFT_OUT for reason in reasons['unjudged'].values())} pairs, "
                  f"{self.listed} items listed")
        tuning = {query.id for query in query_set.queries if not query.held_out}
        for label, rows in reasons.items():
            if not production:
                visible = {pair: reason for pair, reason in rows.items() if pair[1] in tuning}
                if query_set.half == "all":
                    print(f"  {label} pairs, held-out: {len(rows) - len(visible)}")
            else:
                visible = rows
            for (model, qid, key), reason in sorted(visible.items()):
                print(f"  {model} {qid} {key}: {reason}")
        print(f"second judge {self.second_model}: {self.agreement}")


def _judgment_input(judge, store, extra, *, blind_gate):
    saved, token = store.read(judge)
    local = _read_judgments(extra, judge.model, judge.prompt.hash, blind_gate=blind_gate)
    return local, saved, token


def prepare_judgments(setup, extra):
    """Validate judgments before reading items or publishing answers."""
    if setup.prompt is None:
        if extra:
            raise ScoreRefused("a local judgments file needs the judge prompt to check its prompt hash")
        inputs = {}
    else:
        inputs = {setup.model: _judgment_input(
            Judge(setup.model, setup.prompt), setup.store, extra, blind_gate=setup.blind_gate)}
        if setup.sample is None and not setup.second_uses_pool:
            inputs[setup.second_model] = _judgment_input(
                Judge(setup.second_model, setup.prompt), setup.store, b"", blind_gate=setup.blind_gate)
    return replace(setup, inputs=inputs)


def _selected_pairs(query_set, pairs):
    """Keep only the selected queries in a working map of (query, item) pairs.

    Published judgments stay whole: _grade still writes back every row it read.
    """
    if query_set is None or (query_set.half == "all" and not query_set.excluded_query_ids):
        return pairs
    query_ids = {query.id for query in query_set.queries}
    return {pair: value for pair, value in pairs.items() if pair[0] in query_ids}


def _grade(judge, store, items, queries, candidates, stored, gateway, workers, *, inputs, query_set=None,
           left_out=None, asked=None):
    local, judgments, token = inputs
    rows = _selected_pairs(query_set, _merge_judgments(local, judgments))

    missing = [pair for pair in candidates if pair not in stored and (pair not in rows or not _answered(rows[pair]))]
    if query_set is not None and query_set.version >= 3:
        for qid, key in missing:
            output_token(qid, "judgment query id", "query_id")
            checked_item_key(key)

    def grade(pair):
        qid, key = pair
        hit = candidates[pair] or {}
        if withheld := _withheld(items, key, left_out, asked):
            verdict, calls = {"grade": None, "unjudged": withheld}, 0
        elif (text := items.ranked_text(key, hit, fresh=left_out is not None)) is None:
            verdict, calls = {"grade": None, "unjudged": "item unavailable"}, 0
        else:
            prompt = judge.prompt.fill(queries[qid], text)
            verdict, calls = _gateway_grade(judge, prompt, gateway.url, gateway.token())
        row = {"query": qid, "item": key, **verdict, "model": judge.model,
               "prompt": judge.prompt.hash, "at": datetime.now(timezone.utc).isoformat(timespec="seconds")}
        return pair, row, calls

    calls = 0
    graded = 0
    failure = None
    if missing:
        threads = ThreadPoolExecutor(max_workers=workers)
        futures = [threads.submit(grade, pair) for pair in missing]
        try:
            for future in as_completed(futures):
                if future.exception() is not None:
                    failure = future.exception()



                    break
        finally:
            threads.shutdown(wait=True, cancel_futures=True)

        for future in futures:
            if future.cancelled() or future.exception() is not None:
                continue
            pair, row, count = future.result()
            judgments[pair] = row
            calls += count
            graded += 1
    if graded:

        store.write(judge, judgments, token, graded)
    if failure is not None:
        if isinstance(failure, GatewayUnavailable):
            raise ScoreRefused(f"{failure}; {graded} grades written to {store.target(judge)}") from None
        raise failure
    rows = _selected_pairs(query_set, _merge_judgments(local, judgments))
    grades = _judgment_grades(rows, stored)
    unjudged = _pair_reasons(rows, candidates, stored, judge.model, "unjudged")
    refused = _pair_reasons(rows, candidates, stored, judge.model, "refused")
    return grades, calls, unjudged, refused


def _sample_pairs(pool):
    pairs = sorted(pool)
    return random.Random(4896).sample(pairs, 200) if len(pairs) > 200 else pairs


def read_known_grades(query_set, setup):
    """Load grades without contacting the gateway or writing judgments."""
    model = setup.model
    if setup.prompt is None:
        rows = {}
        digest = (prompt_hash(query_set.meta.get("judge_prompt_hash")) if query_set.version >= 3
                  else query_set.meta["judge_prompt"])
        judge_id = f"{model}@{digest}"
    else:
        local, saved, _ = setup.inputs[model]
        judge = Judge(model, setup.prompt)
        rows = _selected_pairs(query_set, _merge_judgments(local, saved))
        judge_id = judge.id
    original = pool_grades(query_set) if setup.set_judge else {}
    grades = _judgment_grades(rows, original)
    unjudged = _pair_reasons(rows, rows, original, model, "unjudged")
    refused = _pair_reasons(rows, rows, original, model, "refused")
    sample = setup.sample
    if sample is None:
        pool = original if setup.set_judge else pool_grades(query_set)
        pairs = _sample_pairs(pool)
        if setup.second_uses_pool:
            second_grades = pool
        elif setup.prompt is not None:
            _, saved, _ = setup.inputs[setup.second_model]
            second_rows = _selected_pairs(query_set, saved)
            second_grades = _judgment_grades(second_rows, {})
            if query_set.version >= 3:
                unjudged.update(_pair_reasons(second_rows, pairs, {}, setup.second_model, "unjudged"))
                refused.update(_pair_reasons(second_rows, pairs, {}, setup.second_model, "refused"))
        else:
            second_grades = {}
        sample = {pair: second_grades.get(pair) for pair in pairs}
    agreement_pairs = frozenset(sample) if query_set.version >= 3 else frozenset()
    return JudgingResult(judge_id, grades, 0, unjudged, refused, setup.second_model,
                         kappa_text(original if setup.set_judge else grades, sample), agreement_pairs,
                         listed=None if setup.left_out is None else len(setup.left_out))


def grade_runs(query_set, items, candidates, setup, *, baseline_runs=()):
    """Grade scored candidates, plus the selected stored pool and raw baseline top 10 for a new judge."""
    use_stored = setup.set_judge
    original = pool_grades(query_set)
    judge = Judge(setup.model, setup.prompt)
    sample = setup.sample
    candidates = _selected_pairs(query_set, candidates)
    queries = {query.id: query for query in query_set.queries}
    left_out = _with_ask_documents(items, setup.left_out) if setup.left_out else setup.left_out
    if not use_stored:
        candidates = dict.fromkeys(original) | candidates
        for run in baseline_runs:
            for line in run.lines:
                if not query_set.keeps_query(line["id"]):
                    continue
                if standing_request(line) is not None:
                    for hit in line["results"][:TOP]:
                        pair = line["id"], item_key(hit["kind"], hit["id"])
                        merge_candidate(candidates, pair, hit)
    grades, calls, unjudged, refused = _grade(judge, setup.store, items, queries, candidates,
                                             original if use_stored else {}, setup.gateway, setup.workers,
                                             inputs=setup.inputs[setup.model], query_set=query_set,
                                             left_out=left_out, asked=setup.asked)
    if sample is None:
        pairs = _sample_pairs(original)
        if setup.second_uses_pool:
            sample = {pair: original[pair] for pair in pairs}
        else:
            candidates = {pair: candidates.get(pair) for pair in pairs}
            second_grades, count, failures, refusals = _grade(
                Judge(setup.second_model, setup.prompt), setup.store, items, queries, candidates, {},
                setup.gateway, setup.workers, inputs=setup.inputs[setup.second_model], query_set=query_set,
                left_out=left_out, asked=setup.asked)
            sample = {pair: second_grades[pair] for pair in pairs}
            calls += count
            unjudged.update(failures)
            refused.update(refusals)

    agreement = kappa_text(original if use_stored else grades, sample)
    return JudgingResult(judge.id, grades, calls, unjudged, refused, setup.second_model, agreement,
                         listed=None if setup.left_out is None else len(setup.left_out))
