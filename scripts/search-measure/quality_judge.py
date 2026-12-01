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
from urllib.parse import urlsplit
from urllib.request import Request, build_opener

from dispatch_read import NoRedirect
from quality_dispatch import write_artifact
from quality_run import standing_request
from quality_score import TOP, ScoreRefused, merge_candidate, weighted_kappa
from quality_set import item_key, jsonl_object_lines

DEFAULT_KEY_ENV = "LEGION_GATEWAY_KEY_INFRA"
DEFAULT_WORKERS = 4
SECOND_JUDGE = "openai/gpt-6.2-sol"
OPENAI_SECOND_JUDGE = "claude-opus-5-5"
_FIELDS = re.compile(r"\{(query|project|context|item_text)\}")
# The gateway can throttle for minutes. The waits add up to about eight minutes.
_GATEWAY_WAITS = (2, 5, 15, 30, 60, 120, 240)
# The gateway's Claude models think before they answer, and the thinking counts against max_tokens.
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


def parse_models_under_test(models_under_test):
    """Validate the model selection before either judge is known."""
    models = tuple(models_under_test or ())
    if not models:
        raise ScoreRefused("specify --model-under-test at least once. Use --model-under-test none if testing no model.")
    if "none" in models:
        if any(model != "none" for model in models):
            raise ScoreRefused("do not combine --model-under-test none with a model name")
        return ()
    for model in models:
        model_family(model)
    return models


def _default_second_judge(family):
    return OPENAI_SECOND_JUDGE if family == "openai" else SECOND_JUDGE


def check_models_under_test(judge_model, models_under_test, second_model=None):
    """Check the CLI model names against both judges and return the named models as a tuple."""
    models = parse_models_under_test(models_under_test)
    _checked_second_judge(judge_model, models, second_model)
    return models


def _checked_second_judge(judge_model, models, second_model):
    family = model_family(judge_model)
    tested_families = {model_family(model) for model in models}
    if family in tested_families:
        raise ScoreRefused(f"judge {judge_model} shares the {family} family with a model under test")
    if second_model is None:
        second_model = _default_second_judge(family)
    second_family = model_family(second_model)
    if second_family == family:
        raise ScoreRefused(f"second judge {second_model} shares the {family} family with judge {judge_model}")
    if second_family in tested_families:
        raise ScoreRefused(f"second judge {second_model} shares the {second_family} family with a model under test")
    return second_model


def add_judge_arguments(parser):
    parser.add_argument("--judge-model", help="use this model instead of the set's judge")
    parser.add_argument("--model-under-test", action="append", metavar="MODEL",
                        help="required: repeat for each model under test, or use none when testing no model")
    parser.add_argument("--gateway-url", help="default: ANTHROPIC_BASE_URL")
    parser.add_argument("--gateway-key-env", default=DEFAULT_KEY_ENV, metavar="NAME")
    parser.add_argument("--judge-workers", type=int, default=DEFAULT_WORKERS)
    parser.add_argument("--no-judge", action="store_true", help="score known grades only, without calling the gateway")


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
        return hashlib.sha256(f"{self.system}\n{self.user}".encode()).hexdigest()[:12]

    def fill(self, query, item_text):
        fields = {"query": query.text, "project": query.filters.get("project") or "none",
                  "context": query.context_text(), "item_text": item_text}
        return _FIELDS.sub(lambda match: fields[match[1]], self.user)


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


def load_prompt(query_set, artifacts):
    return JudgePrompt.parse(artifacts.read_document(query_set.meta["judge_prompt"]))


def pool_grades(query_set):
    return {(query.id, key): grade for query in query_set.queries for key, grade in query.pool.items()}


def _jsonl(data, label):
    return jsonl_object_lines(data.splitlines(), label, ScoreRefused)


def sample_grades(data):
    model, grades = None, {}
    for number, row in _jsonl(data or b"", "sample"):
        pair, score, current_model = row.get("pair"), row.get("score"), row.get("model")
        qid, sep, key = pair.partition("|") if isinstance(pair, str) else ("", "", "")
        if not (qid and sep and key):
            raise ScoreRefused(f"sample line {number}: expected a query id and item key in pair")
        if type(score) is not int or not 0 <= score <= 3:
            raise ScoreRefused(f"sample line {number}: expected an integer score from 0 to 3")
        if not isinstance(current_model, str) or not current_model or model not in (None, current_model):
            raise ScoreRefused(f"sample line {number}: expected the same second judge model for every pair")
        if (qid, key) in grades:
            raise ScoreRefused(f"sample line {number}: duplicate {pair}")
        model = current_model
        grades[qid, key] = score
    return model, grades


def kappa_text(first, second):
    pairs = [(first[pair], grade) for pair, grade in second.items()
             if grade is not None and first.get(pair) is not None]
    kappa = weighted_kappa([left for left, _ in pairs], [right for _, right in pairs])
    value = "n/a" if kappa is None else f"{kappa:.3f}"
    return f"linear weighted kappa {value} over {len(pairs)} pairs"


def _read_judgments(data, model, prompt_hash=None, *, label="judgments"):
    judgments = {}
    agreed_hash = prompt_hash
    for number, row in _jsonl(data, label):
        qid, key, grade = row.get("query"), row.get("item"), row.get("grade")
        reasons = [row[name] for name in ("unjudged", "refused") if name in row]
        if (not isinstance(qid, str) or not qid or not isinstance(key, str) or not key
                or not isinstance(row.get("at"), str) or "grade" not in row
                or (grade is None and (len(reasons) != 1 or not isinstance(reasons[0], str)))
                or (grade is not None and (reasons or type(grade) is not int or not 0 <= grade <= 3))):
            raise ScoreRefused(f"{label} line {number}: invalid judgment")
        current_hash = row.get("prompt")
        if prompt_hash is None:
            if (row.get("model") != model or not isinstance(current_hash, str)
                    or not re.fullmatch(r"[a-f0-9]{12}", current_hash) or agreed_hash not in (None, current_hash)):
                raise ScoreRefused(f"{label} line {number}: expected the set's judge model and one prompt hash")
            agreed_hash = current_hash
        elif row.get("model") != model or current_hash != prompt_hash:
            raise ScoreRefused(f"{label} line {number}: expected judge {model}@{prompt_hash}")
        if (qid, key) in judgments:
            raise ScoreRefused(f"{label} line {number}: duplicate {qid} {key}")
        judgments[qid, key] = row
    return judgments


def _answered(row):
    return row["grade"] is not None or "refused" in row


def _merge_judgments(local, saved):
    # Prefer the saved judgment unless only the local row answers the pair.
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
    key: str = field(repr=False)
    key_env: str


def _gateway_settings(gateway_url, key_env):
    url = gateway_url or os.environ.get("ANTHROPIC_BASE_URL", "")
    key = os.environ.get(key_env)
    try:
        parsed = urlsplit(url)
        valid_url = (parsed.scheme in ("http", "https") and parsed.hostname and parsed.username is None
                     and parsed.password is None and not parsed.query and not parsed.fragment
                     and not any(character.isspace() for character in url)
                     and (parsed.port is None or parsed.port > 0))
    except ValueError:
        valid_url = False
    if not valid_url:
        raise ScoreRefused("give an HTTP(S) gateway URL with --gateway-url or ANTHROPIC_BASE_URL")
    if not key or not all("!" <= character <= "~" for character in key):
        raise ScoreRefused(f"set the gateway key environment variable {key_env}")
    return _Gateway(url, key, key_env)


@dataclass(frozen=True)
class JudgingSetup:
    model: str
    second_model: str
    sample: dict
    prompt: JudgePrompt | None
    gateway: _Gateway | None
    workers: int
    inputs: dict | None = field(default=None, repr=False)


def check_judging(query_set, artifacts, *, judge_model=None, models_under_test, no_judge=False,
                  gateway_url=None, gateway_key_env=DEFAULT_KEY_ENV, workers=DEFAULT_WORKERS):
    """Resolve judging before a search, item read, or write.

    models_under_test is the tuple from parse_models_under_test.
    Pass artifacts=None only for promptless scoring with no_judge=True.
    """
    set_model = query_set.meta["judge_model"]
    model = judge_model or set_model
    if no_judge and artifacts is None and model != set_model:
        raise ScoreRefused("--no-judge without the set's prompt requires the set's judge")
    if workers < 1:
        raise ScoreRefused("--judge-workers must be positive")
    sample_model, sample = sample_grades(
        artifacts.read_sample(query_set) if artifacts is not None and model == set_model else None)
    second_model = _checked_second_judge(model, models_under_test, sample_model)
    prompt = load_prompt(query_set, artifacts) if artifacts is not None else None
    gateway = None if no_judge else _gateway_settings(gateway_url, gateway_key_env)
    return JudgingSetup(model, second_model, sample, prompt, gateway, workers)


def _gateway_grade(judge, user, gateway_url, key):
    payload = json.dumps({"model": judge.model, "max_tokens": _MAX_TOKENS, "messages": [
        {"role": "system", "content": judge.prompt.system}, {"role": "user", "content": user},
    ]}).encode()
    request = Request(gateway_url.rstrip("/") + "/v1/chat/completions", data=payload, method="POST",
                      headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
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
            # The prompt's own rule: a malformed answer is retried once, then recorded unjudged.
            if retried_malformed:
                return {"grade": None, "unjudged": "malformed answer"}, calls
            retried_malformed = True
            continue
        # A throttle, a server error or a transport error is the gateway's state, not a judgment:
        # it is waited out, and a gateway that stays down stops the run rather than marking the
        # pair unjudged for good.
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
    second_model: str | None = None
    agreement: str = ""

    def report(self, query_set, *, production=False):
        query_ids = {query.id for query in query_set.queries}
        reasons = {
            label: {pair: reason for pair, reason in rows.items() if pair[1] in query_ids}
            for label, rows in (("unjudged", self.unjudged), ("refused", self.refused))
        }
        print(f"Judge {self.judge_id}: {self.calls} judge calls; "
              f"{len(reasons['unjudged'])} unjudged pairs; {len(reasons['refused'])} refused pairs")
        tuning = {query.id for query in query_set.queries if not query.held_out} if not production else set()
        for label, rows in reasons.items():
            if not production:
                visible = {pair: reason for pair, reason in rows.items() if pair[1] in tuning}
                print(f"  {label} pairs, held-out: {len(rows) - len(visible)}")
            else:
                visible = rows
            for (model, qid, key), reason in sorted(visible.items()):
                print(f"  {model} {qid} {key}: {reason}")
        if self.second_model:
            print(f"second judge {self.second_model}: {self.agreement}")


def _judgment_input(judge, artifacts, extra):
    data, token = artifacts.read_judgments(judge.filename)
    saved = _read_judgments(data, judge.model, judge.prompt.hash, label=judge.filename)
    local = _read_judgments(extra, judge.model, judge.prompt.hash, label=judge.filename)
    return local, saved, token


def prepare_judgments(artifacts, setup, extra):
    """Validate judgments before reading items or publishing answers."""
    if setup.prompt is None:
        inputs = {setup.model: (_read_judgments(extra, setup.model), {}, None)}
    else:
        inputs = {setup.model: _judgment_input(Judge(setup.model, setup.prompt), artifacts, extra)}
        if setup.gateway is not None and not setup.sample:
            inputs[setup.second_model] = _judgment_input(Judge(setup.second_model, setup.prompt), artifacts, b"")
    return replace(setup, inputs=inputs)


def _input_for(setup, model):
    return None if setup.inputs is None else setup.inputs[model]


def _grade(judge, artifacts, items, queries, candidates, stored, gateway, workers, extra=b"", *, inputs=None):
    local, judgments, token = inputs if inputs is not None else _judgment_input(judge, artifacts, extra)
    rows = _merge_judgments(local, judgments)
    # A later run retries an unjudged pair, but not a grade or a model refusal.
    missing = [pair for pair in candidates if pair not in stored and (pair not in rows or not _answered(rows[pair]))]

    def grade(pair):
        qid, key = pair
        hit = candidates[pair] or {}
        text = items.text(key, block_id=hit.get("block_id"), snippet=hit.get("snippet"))
        if text is None:
            verdict, calls = {"grade": None, "unjudged": "item unavailable"}, 0
        else:
            prompt = judge.prompt.fill(queries[qid], text)
            verdict, calls = _gateway_grade(judge, prompt, gateway.url, gateway.key)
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
                    # Leave the loop: a future that shutdown cancels before it starts never wakes
                    # as_completed (only the worker that would have run it notifies the waiter),
                    # so a loop that went on waiting would wait for ever.
                    break
        finally:
            threads.shutdown(wait=True, cancel_futures=True)
        # Every call that finished, before the failure or while the running ones ended, is kept.
        for future in futures:
            if future.cancelled() or future.exception() is not None:
                continue
            pair, row, count = future.result()
            judgments[pair] = row
            calls += count
            graded += 1
    if graded:
        # Written before a failure is raised, so the next run grades only what this one did not.
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / judge.filename
            with path.open("w", encoding="utf-8") as stream:
                for row in judgments.values():
                    stream.write(json.dumps(row) + "\n")
            write_artifact(artifacts.issue, judge.filename, path, token=token, omit_env=gateway.key_env)
    if failure is not None:
        if isinstance(failure, GatewayUnavailable):
            raise ScoreRefused(f"{failure}; {graded} grades written to {judge.filename}") from None
        raise failure
    rows = _merge_judgments(local, judgments)
    grades = _judgment_grades(rows, stored)
    unjudged = _pair_reasons(rows, candidates, stored, judge.model, "unjudged")
    refused = _pair_reasons(rows, candidates, stored, judge.model, "refused")
    return grades, calls, unjudged, refused


def read_known_grades(query_set, artifacts, setup, extra):
    """Load grades without contacting the gateway or writing judgments."""
    prompt_name = query_set.meta["judge_prompt"]
    model = setup.model
    inputs = _input_for(setup, model)
    if setup.prompt is None:
        rows = inputs[0] if inputs is not None else _read_judgments(extra, model)
        prompt = next(iter(rows.values()))["prompt"] if rows else prompt_name
        judge_id = f"{model}@{prompt}"
    else:
        judge = Judge(model, setup.prompt)
        local, saved, _ = inputs if inputs is not None else _judgment_input(judge, artifacts, extra)
        rows = _merge_judgments(local, saved)
        judge_id = judge.id
    original = pool_grades(query_set) if model == query_set.meta["judge_model"] else {}
    grades = _judgment_grades(rows, original)
    unjudged = _pair_reasons(rows, rows, original, model, "unjudged")
    refused = _pair_reasons(rows, rows, original, model, "refused")
    if setup.sample:
        return JudgingResult(judge_id, grades, 0, unjudged, refused, setup.second_model,
                             kappa_text(original, setup.sample))
    return JudgingResult(judge_id, grades, 0, unjudged, refused)


def grade_runs(query_set, artifacts, items, candidates, setup, *, baseline_runs=(), extra_judgments=b""):
    """Grade scored candidates, plus the full stored pool and raw baseline top 10 for a new judge."""
    use_stored = setup.model == query_set.meta["judge_model"]
    original = pool_grades(query_set)
    judge = Judge(setup.model, setup.prompt)
    sample = setup.sample
    queries = {query.id: query for query in query_set.queries}
    if not use_stored:
        candidates = dict.fromkeys(original) | candidates
        for run in baseline_runs:
            for line in run.lines:
                if standing_request(line) is not None:
                    for hit in line["results"][:TOP]:
                        pair = line["id"], item_key(hit["kind"], hit["id"])
                        merge_candidate(candidates, pair, hit)
    grades, calls, unjudged, refused = _grade(judge, artifacts, items, queries, candidates,
                                             original if use_stored else {}, setup.gateway, setup.workers,
                                             extra=extra_judgments, inputs=_input_for(setup, setup.model))
    if not sample:
        pairs = sorted(original)
        if len(pairs) > 200:
            pairs = random.Random(4896).sample(pairs, 200)
        candidates = {pair: candidates.get(pair) for pair in pairs}
        sample, count, failures, refusals = _grade(Judge(setup.second_model, setup.prompt), artifacts, items, queries,
                                                   candidates, {}, setup.gateway, setup.workers,
                                                   inputs=_input_for(setup, setup.second_model))
        sample = {pair: sample[pair] for pair in pairs}
        calls += count
        unjudged.update(failures)
        refused.update(refusals)
    # A stored sample may name a pair not in the current set's pools.
    agreement = kappa_text({pair: grades.get(pair) for pair in original}, sample)
    return JudgingResult(judge.id, grades, calls, unjudged, refused, setup.second_model, agreement)
