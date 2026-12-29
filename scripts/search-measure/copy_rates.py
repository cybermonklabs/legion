"""Compute the admission estimate shared by a copy run and its --estimate mode.

Pass builds in their planned serving order, with profile rows expanded and Job
placeholders intact. The caller orders the builds and owns all Job operations.
"""

import json
import math
import re
import subprocess
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import urlsplit

from quality_output import choice, fields, fingerprint, join, message, phrase, position

CACHE_PORT = 8443
DEADLINE_SECONDS = 43_200
MARGIN_SECONDS = 3_600
BOUND_SECONDS = DEADLINE_SECONDS - MARGIN_SECONDS
DEFAULT_RESTORE_SECONDS = 7_200
DEFAULT_AZURE_DEPLOYMENT = "embed-v-4-0"

_AZURE_DEPLOYMENT = "DISPATCH_AZURE_EMBED_DEPLOYMENT"
_VERTEX_LOCATION = "DISPATCH_VERTEX_LOCATION"
_VERTEX_MODEL = "DISPATCH_VERTEX_MODEL"
_VERTEX_ENDPOINT = "DISPATCH_VERTEX_ENDPOINT_ID"
_MATCH_FIELDS = {
    "azure": ((_AZURE_DEPLOYMENT, "azure_deployment"),),
    "vertex": ((_VERTEX_LOCATION, "vertex_location"), (_VERTEX_MODEL, "vertex_model")),
    "vertex-endpoint": ((_VERTEX_LOCATION, "vertex_location"), (_VERTEX_ENDPOINT, "vertex_endpoint_id")),
}
_TEST_SETTINGS = ("rate_items_per_minute", "unmatched_embedder")


@dataclass(frozen=True)
class BuildEstimate:
    """One build's charge. None means the value is unavailable, not zero."""

    name: str
    identity: str | None
    vector_set: tuple[str, str] | None
    whole_embedding: bool | None
    rate_items_per_minute: float | None
    whole_embedding_seconds: float | None
    measured_items_per_minute: float | None = None
    estimated_tokens_per_item: float | None = None


@dataclass(frozen=True)
class Estimate:
    """The complete admission decision. A missing charge leaves the sum unavailable."""

    restore_seconds: float
    items: int
    builds: tuple[BuildEstimate, ...]
    sum_seconds: float | None
    deadline_seconds: int
    margin_seconds: int
    bound_seconds: int
    answer: str
    reasons: tuple[str, ...]
    whole_embedding_seconds_above_zero: bool


def embedder_kind(rows):
    kind = rows.get("DISPATCH_EMBEDDER", "").strip()
    if not kind and rows.get("DISPATCH_DEV_EMBEDDER", "").strip() == "1":
        return "dev"
    return kind or "bedrock"


def _match_rows(rows, kind):
    values = {"DISPATCH_EMBEDDER": kind}
    for row, _ in _MATCH_FIELDS[kind]:
        value = rows.get(row, "").strip()
        if row == _AZURE_DEPLOYMENT:
            value = value or DEFAULT_AZURE_DEPLOYMENT
        if not value:
            raise ValueError(f"{row} is required for DISPATCH_EMBEDDER={kind}")
        values[row] = value
    return values


def identity(rows):
    """Return the current embedder's vector identity, or raise ValueError if unsupported."""
    kind = embedder_kind(rows)
    if kind == "dev" and not rows.get("DISPATCH_EMBEDDER", "").strip():
        return "dev:hashed-words-v1"
    if kind == "bedrock":
        raise ValueError("Bedrock is not supported (DISPATCH_EMBEDDER is unset or bedrock)")
    if kind not in _MATCH_FIELDS:
        raise ValueError(f"DISPATCH_EMBEDDER={kind!r} is not supported")

    values = _match_rows(rows, kind)
    if kind == "azure":
        endpoint = rows.get("DISPATCH_AZURE_EMBED_ENDPOINT", "").strip()
        if endpoint == "{cache_endpoint}":
            host = f"127.0.0.1:{CACHE_PORT}"
        else:
            try:
                parsed = urlsplit(endpoint)
                host = parsed.netloc.lower()
                valid = parsed.scheme and parsed.hostname and "@" not in parsed.netloc
            except ValueError:
                valid = False
            if not valid:
                raise ValueError("DISPATCH_AZURE_EMBED_ENDPOINT must be an absolute URL with a host")
        return f"azure:{host}/{values[_AZURE_DEPLOYMENT]}"
    model_row = _VERTEX_MODEL if kind == "vertex" else _VERTEX_ENDPOINT
    return f"{kind}:{values[_VERTEX_LOCATION]}/{values[model_row]}"


def vector_set(rows):
    """Return (embedder identity, embedded text version) for a build."""
    return identity(rows), rows.get("DISPATCH_EMBED_TEXT_VERSION") or "1"


def _token_setting(kind):
    if kind == "azure":
        return "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
    return "DISPATCH_VERTEX_EMBED_TOKENS_PER_MINUTE"


def _inspect_builds(builds, source, test, *, blind_gate):
    """Collect refusals in priority order, without reading a rate record."""
    next_rows, quotas, dev_builds, unsupported = [], [], [], []
    sets = []
    for build in builds:
        name, rows = build["name"], build["rows"]
        kind = embedder_kind(rows)
        if blind_gate:
            label = position("build", build["slot"])
        for row in sorted(rows):
            if row.startswith("DISPATCH_NEXT_"):
                next_rows.append(message("{}: a next-embedder setting is set. A copy run times current embedders only.",
                                         label) if blind_gate else
                                 f"{name}: {row} is set. A copy run times current embedders only.")
        if kind in _MATCH_FIELDS:
            setting = _token_setting(kind)
            quota = rows.get(setting, "").strip()
            if not quota:
                quotas.append(message("{}: an embedder tokens-per-minute setting is required", label) if blind_gate
                              else f"{name}: {setting} is required for DISPATCH_EMBEDDER={kind}")
            elif not re.fullmatch(r"\+?[0-9]+", quota) or not int(quota):
                quotas.append(message("{}: the embedder tokens-per-minute setting must be a positive integer",
                                      label) if blind_gate else f"{name}: {setting} must be a positive integer")
        if source == "copy" and kind == "dev":
            dev_builds.append(message("{}: DISPATCH_DEV_EMBEDDER is not allowed on a copy", label) if blind_gate
                              else f"{name}: DISPATCH_DEV_EMBEDDER is not allowed on a copy")
        try:
            sets.append(vector_set(rows))
        except ValueError as exc:
            unsupported.append(message("{}: invalid or unsupported embedder settings", label) if blind_gate
                               else f"{name}: {exc}")
            sets.append(None)
    test_settings = []
    if source == "copy":
        test_settings = [message("{}: test settings are not allowed on a copy", choice(key, _TEST_SETTINGS))
                         if blind_gate else f"{key}: test settings are not allowed on a copy"
                         for key in _TEST_SETTINGS if key in test]
    return sets, next_rows + quotas + dev_builds + test_settings + unsupported


def _whole_embeddings(builds, sets, source):
    whole = set()
    if source == "copy":




        production = [key for build, key in zip(builds, sets)
                      if key is not None and build["production_model"] and not build["mark"]]
        whole.update(key for key in production if key[1] == production[0][1])
    for build, key in zip(builds, sets):
        if key is None:
            yield None
        else:
            yield build["mark"] or key not in whole
            whole.add(key)


def _number(value, field, *, positive=False):
    if (type(value) not in (int, float) or not math.isfinite(value)
            or value < 0 or (positive and value == 0)):
        raise ValueError(f"{field} must be a {'positive' if positive else 'non-negative'} finite number")
    return value


def _rate(rows, kind, entries, test):
    """Return (rate, measured items/minute, estimated tokens/item), or None if unmatched."""
    if test.get("unmatched_embedder"):
        return None
    if "rate_items_per_minute" in test:
        return _number(test["rate_items_per_minute"], "rate_items_per_minute", positive=True), None, None
    values = _match_rows(rows, kind)
    for entry in entries:
        if entry["kind"] != kind or any(entry[field] != values[row] for row, field in _MATCH_FIELDS[kind]):
            continue
        measured = _number(entry["measured_items_per_minute"], "measured_items_per_minute", positive=True)
        tokens = _number(entry["estimated_tokens_per_item"], "estimated_tokens_per_item", positive=True)
        setting = int(rows[_token_setting(kind)])
        return min(measured, 2 * setting / (3 * tokens)), measured, tokens
    return None


def estimate(builds, source, *, items, restore_seconds, rates, test, blind_gate=False):
    """Return an Estimate for ordered builds on a 'copy' or 'seeded' database.

    Pass the decoded embedder rate record as rates, or None if no record exists.
    Pass a zero-argument loader instead to defer the artifact read until after
    the row checks. An unknown charge makes sum_seconds None.
    """
    if source not in ("copy", "seeded"):
        raise ValueError("source must be 'copy' or 'seeded'")
    items = _item_count(items, "items")
    _number(restore_seconds, "restore_seconds")
    builds = tuple(builds)
    sets, reasons = _inspect_builds(builds, source, test, blind_gate=blind_gate)
    preflight_ok = not reasons
    entries = ()
    if (preflight_ok and not (test.get("unmatched_embedder") or "rate_items_per_minute" in test)
            and any(embedder_kind(build["rows"]) in _MATCH_FIELDS for build in builds)):
        record = rates() if callable(rates) else rates
        if record is not None:
            entries = record["entries"]

    results = []
    for build, key, whole in zip(builds, sets, _whole_embeddings(builds, sets, source)):
        rows = build["rows"]
        kind = embedder_kind(rows)
        rate = measured = tokens = None
        seconds = None if whole is None or (whole and kind != "dev") else 0
        if preflight_ok and kind in _MATCH_FIELDS:
            match = _rate(rows, kind, entries, test)
            if match is not None:
                rate, measured, tokens = match
                if whole:
                    seconds = 60 * items / rate
            elif whole:
                if blind_gate:
                    reasons.append(message("{}: no embedder-rates.json entry matches the embedder settings",
                                           position("build", build["slot"])))
                else:
                    setting = _token_setting(kind)
                    match_rows = _match_rows(rows, kind) | {setting: rows[setting]}
                    settings = ", ".join(f"{row}={value!r}" for row, value in match_rows.items())
                    reasons.append(f"{build['name']}: no embedder-rates.json entry matches {settings}")
        results.append(BuildEstimate(build["name"], key[0] if key else None, key, whole,
                                     rate, seconds, measured, tokens))

    charges = [row.whole_embedding_seconds for row in results]
    total = None
    if preflight_ok and None not in charges:
        total = math.fsum([restore_seconds, *charges])
        if total > BOUND_SECONDS:
            reasons.append(message("Estimated time {} s exceeds the {} s bound", total, BOUND_SECONDS) if blind_gate
                           else f"Estimated time {total} s exceeds the {BOUND_SECONDS} s bound")
    return Estimate(restore_seconds, items, tuple(results), total, DEADLINE_SECONDS, MARGIN_SECONDS,
                    BOUND_SECONDS, "refused" if reasons else "admitted", tuple(reasons),
                    any(seconds is not None and seconds > 0 for seconds in charges))


def public_identity(value):
    if value == "dev:hashed-words-v1":
        return phrase("dev:hashed-words-v1")
    return fingerprint(value, "embedder identity") if value is not None else None


def public_vector_set(value):
    if value is None:
        return None
    identity, version = value
    return [public_identity(identity), int(version) if re.fullmatch(r"[1-9][0-9]{0,8}", version)
            else fingerprint(version, "embedded text version")]


def public_estimate(result, builds):
    by_slot = sorted(zip(builds, result.builds, strict=True), key=lambda pair: pair[0]["slot"])
    return fields(restore_seconds=result.restore_seconds, items=result.items, sum_seconds=result.sum_seconds,
                  deadline_seconds=result.deadline_seconds, margin_seconds=result.margin_seconds,
                  bound_seconds=result.bound_seconds, answer=choice(result.answer, ("admitted", "refused")),
                  reasons=result.reasons, whole_embedding_seconds_above_zero=result.whole_embedding_seconds_above_zero,
                  builds=[fields(name=position("build", plan["slot"]), identity=public_identity(row.identity),
                                 vector_set=public_vector_set(row.vector_set), whole_embedding=row.whole_embedding,
                                 rate_items_per_minute=row.rate_items_per_minute,
                                 whole_embedding_seconds=row.whole_embedding_seconds,
                                 measured_items_per_minute=row.measured_items_per_minute,
                                 estimated_tokens_per_item=row.estimated_tokens_per_item)
                          for plan, row in by_slot])


def format_public_estimate(result, builds):
    record = public_estimate(result, builds)
    unavailable = phrase("not available")

    def show(value):
        return unavailable if value is None else value

    lines = [message("Restore seconds: {}", record["restore_seconds"]), message("Items: {}", record["items"])]
    for build in record["builds"]:
        vector_set = build["vector_set"]
        whole = build["whole_embedding"]
        lines.extend((message("Build: {}", build["name"]),
                      message("  Identity: {}", show(build["identity"])),
                      message("  Vector set: {}", unavailable if vector_set is None else join(vector_set)),
                      message("  Whole embedding: {}", unavailable if whole is None else
                              phrase("yes") if whole else phrase("no")),
                      message("  Rate (items/minute): {}", show(build["rate_items_per_minute"])),
                      message("  Whole embedding seconds: {}", show(build["whole_embedding_seconds"]))))
        if build["measured_items_per_minute"] is not None:
            lines.append(message("  Measured items/minute: {}", build["measured_items_per_minute"]))
            lines.append(message("  Estimated tokens/item: {}", build["estimated_tokens_per_item"]))
    lines.extend((message("Sum seconds: {}", show(record["sum_seconds"])),
                  message("Deadline seconds: {}", record["deadline_seconds"]),
                  message("Margin seconds: {}", record["margin_seconds"]),
                  message("Bound seconds: {}", record["bound_seconds"]),
                  message("Answer: {}", record["answer"])))
    lines.extend(message("Reason: {}", reason) for reason in record["reasons"])
    return join(lines, sep="\n")


def format_estimate(result):
    """Return plain lines with the same numbers and decision for either command mode."""
    def show(value):
        return "not available" if value is None else str(value)

    lines = [f"Restore seconds: {result.restore_seconds}", f"Items: {result.items}"]
    for build in result.builds:
        whole = "yes" if build.whole_embedding else "no"
        if build.whole_embedding is None:
            whole = "not available"
        lines.extend((f"Build: {build.name}",
                      f"  Identity: {show(build.identity)}",
                      f"  Vector set: {show(build.vector_set)}",
                      f"  Whole embedding: {whole}",
                      f"  Rate (items/minute): {show(build.rate_items_per_minute)}",
                      f"  Whole embedding seconds: {show(build.whole_embedding_seconds)}"))
        if build.measured_items_per_minute is not None:
            lines.append(f"  Measured items/minute: {build.measured_items_per_minute}")
            lines.append(f"  Estimated tokens/item: {build.estimated_tokens_per_item}")
    lines.extend((f"Sum seconds: {show(result.sum_seconds)}",
                  f"Deadline seconds: {result.deadline_seconds}",
                  f"Margin seconds: {result.margin_seconds}",
                  f"Bound seconds: {result.bound_seconds}",
                  f"Answer: {result.answer}"))
    lines.extend(f"Reason: {reason}" for reason in result.reasons)
    return "\n".join(lines)


def _read_json_artifact(artifacts, name):
    if artifacts.files.get(name) not in artifacts.versions:
        return None
    data = artifacts.read_file(artifacts.files[name])
    try:
        record = json.loads(data)
    except ValueError:
        raise ValueError(f"{artifacts.issue}: {name} is not valid JSON") from None
    if not isinstance(record, dict) or type(record.get("version")) is not int or record["version"] != 1:
        raise ValueError(f"{artifacts.issue}: {name} must be a version 1 object")
    return record


def read_rate_record(artifacts):
    """Read the newest embedder-rates.json, or return None if absent."""
    record = _read_json_artifact(artifacts, "embedder-rates.json")
    if record is not None and not isinstance(record.get("entries"), list):
        raise ValueError(f"{artifacts.issue}: embedder-rates.json must contain an entries list")
    return record


def restore_seconds(artifacts):
    """Read restore seconds from the newest copy-run-times.json, or use 7,200 if absent."""
    record = _read_json_artifact(artifacts, "copy-run-times.json")
    if record is None:
        return DEFAULT_RESTORE_SECONDS
    return _number(record.get("restore_seconds"), "copy-run-times.json restore_seconds")


def _item_count(value, field):
    if type(value) is not int or value < 0:
        raise ValueError(f"{field} must be a non-negative integer")
    return value


def seeded_items(plan_json):
    """Return the item total from the decoded seed plan."""
    return _item_count(plan_json["total"], "seed plan total")


def copy_items(coverage_json):
    """Return total.items from the decoded production search coverage response."""
    return _item_count(coverage_json["total"]["items"], "coverage total.items")


def run_seed_plan(tree, scale, *, run=subprocess.run):
    """Run dispatch-seed --plan in the given repository tree and decode its JSON output."""
    result = run(["go", "run", "./cmd/dispatch-seed", "--plan", "--scale", str(scale)],
                 cwd=Path(tree) / "packages" / "envoy", check=True, capture_output=True, text=True)
    return json.loads(result.stdout)
