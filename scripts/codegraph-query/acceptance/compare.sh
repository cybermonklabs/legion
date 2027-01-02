#!/usr/bin/env bash
# Compares the hosted service's answers with the oracle for task hs (INFRA-6812, verification v21
# c-r36): for each command, standard output, standard error and exit status byte for byte, and the
# commit that the answer names.
#
# Usage: compare.sh [--digest] <oracle> <answers>
#        compare.sh --digests-of <answers dir>      (prints the answers' digests as JSON, no content)
#
# <oracle> is the `oracle` directory of a collected oracle run, or its result.json alone. With
# `<name>.stdout`, `<name>.stderr` and `<name>.exit` beside result.json it is compared in bytes;
# without them (a private repository's run, which keeps only SHA-256 digests and byte counts) it is
# compared by result.json's stdoutSha256/stdoutBytes, stderrSha256/stderrBytes and exitCode.
# <answers> is one of:
#   - a directory with `<name>.json` for each command: the service's whole response. An `answered`
#     response gives `stdout`, `stderr` (strings, compared as UTF-8 bytes), `exitCode` and `commit`;
#     any other state is NOT-ANSWERED.
#   - a directory with `<name>.stdout`, `<name>.stderr`, `<name>.exit` and one `commit` file (another
#     oracle directory; that is how the controls run).
#   - a digest file (or a directory holding result.json with no answer bytes): JSON
#     {"commit", "commands": [{"name", "commit"?, "exitCode", "stdoutSha256", "stdoutBytes",
#     "stderrSha256", "stderrBytes"}]}, as --digests-of prints it.
# When either side is digests, or with --digest, the comparison is in digest mode: each field is
# reported EQUAL or DIFFERENT with byte counts and no content. In bytes mode a DIFFERENT stdout or
# stderr shows the first differing byte (counted from 0) and the bytes around it.
#
# Verdict: FAIL (exit 1) on any DIFFERENT, MISSING or NOT-ANSWERED field or command; else UNKNOWN
# (exit 2) when the oracle's second fresh build has not exactly one result for each compared command
# (a missing result, a result for a command it does not compare, a key repeated in result.json),
# when its two fresh builds disagreed, when its sample holds no symbol in a changed file, or when an
# input cannot be read; else PASS (exit 0).
set -euo pipefail
exec python3 -I - "$@" <<'PY'
import hashlib
import json
import pathlib
import re
import sys

NAME = re.compile(r"[a-z][a-z0-9-]*")
HEX40 = re.compile(r"[0-9a-f]{40}")
HEX64 = re.compile(r"[0-9a-f]{64}")


def unknown(message):
    print(f"UNKNOWN: {message}")
    sys.exit(2)


def sha(data):
    return hashlib.sha256(data).hexdigest()


# An object_pairs_hook for the oracle's result.json: a key given twice in one object is an error, not the last value.
def once(pairs):
    seen = {}
    for key, value in pairs:
        if key in seen:
            raise ValueError(f"an object repeats the key {key!r}")
        seen[key] = value
    return seen


def read_json(path, hook=None):
    try:
        return json.loads(path.read_text(), object_pairs_hook=hook)
    except (OSError, ValueError) as error:
        unknown(f"cannot read {path}: {error}")


def read_commit(path):
    value = path.read_text().strip()
    if not HEX40.fullmatch(value):
        unknown(f"{path} does not hold one 40-hex commit")
    return value


def read_exit(path):
    value = path.read_text().strip()
    return None if value == "null" else int(value)


def digest_entry(name, entry, where):
    for field in ("stdoutSha256", "stderrSha256"):
        if not isinstance(entry.get(field), str) or not HEX64.fullmatch(entry[field]):
            unknown(f"{where}: command {name} has no {field}")
    for field in ("stdoutBytes", "stderrBytes"):
        if not isinstance(entry.get(field), int):
            unknown(f"{where}: command {name} has no {field}")
    return {
        "stdout": (entry["stdoutSha256"], entry["stdoutBytes"], None),
        "stderr": (entry["stderrSha256"], entry["stderrBytes"], None),
        "exit": entry.get("exitCode"),
    }


def bytes_entry(stdout, stderr, exit_code):
    return {
        "stdout": (sha(stdout), len(stdout), stdout),
        "stderr": (sha(stderr), len(stderr), stderr),
        "exit": exit_code,
    }


def load_answers(path):
    """Returns ({name: entry | 'NOT-ANSWERED: ...'}, {name: commit}, is_digest)."""
    entries, commits = {}, {}
    digest_file = path if path.is_file() else None
    if path.is_dir() and (path / "result.json").is_file() and not any(path.glob("*.stdout")):
        digest_file = path / "result.json"
    if digest_file is not None:
        data = read_json(digest_file)
        top = data.get("commit")
        for entry in data.get("commands", []):
            name = entry.get("name")
            if entry.get("state", "answered") != "answered":
                entries[name] = f"NOT-ANSWERED (state {entry.get('state')!r})"
                continue
            entries[name] = digest_entry(name, entry, digest_file)
            commits[name] = entry.get("commit", top)
        return entries, commits, True
    shared = path / "commit"
    for json_path in sorted(path.glob("*.json")):
        name = json_path.stem
        if not NAME.fullmatch(name) or name in ("result", "commands"):
            continue
        response = read_json(json_path)
        if not isinstance(response, dict):
            unknown(f"{json_path} is not a JSON object")
        if response.get("state") != "answered":
            entries[name] = f"NOT-ANSWERED (state {response.get('state')!r})"
            continue
        if not isinstance(response.get("stdout"), str) or not isinstance(response.get("stderr"), str):
            entries[name] = "NOT-ANSWERED (an answered response without stdout and stderr strings)"
            continue
        code = response.get("exitCode")
        entries[name] = bytes_entry(response["stdout"].encode(), response["stderr"].encode(),
                                    code if isinstance(code, int) else None)
        commits[name] = response.get("commit")
    for stdout_path in sorted(path.glob("*.stdout")):
        name = stdout_path.name[: -len(".stdout")]
        if name in entries:
            continue
        stderr_path, exit_path = path / f"{name}.stderr", path / f"{name}.exit"
        if not stderr_path.is_file() or not exit_path.is_file():
            entries[name] = f"NOT-ANSWERED (no {stderr_path.name} or {exit_path.name} beside {stdout_path.name})"
            continue
        entries[name] = bytes_entry(stdout_path.read_bytes(), stderr_path.read_bytes(), read_exit(exit_path))
        commits[name] = read_commit(shared) if shared.is_file() else None
    return entries, commits, False


def digests_of(path):
    entries, commits, _ = load_answers(path)
    out = []
    for name in sorted(entries):
        entry = entries[name]
        if isinstance(entry, str):
            out.append({"name": name, "state": entry.split()[0].lower()})
            continue
        out.append({"name": name, "state": "answered", "commit": commits.get(name), "exitCode": entry["exit"],
                    "stdoutSha256": entry["stdout"][0], "stdoutBytes": entry["stdout"][1],
                    "stderrSha256": entry["stderr"][0], "stderrBytes": entry["stderr"][1]})
    print(json.dumps({"commands": out}, indent=2))


def context(data, offset):
    start = max(0, offset - 24)
    return repr(data[start:offset + 40])[1:] + f" (bytes {start}..{min(len(data), offset + 40)} of {len(data)})"


def main(argv):
    force_digest = False
    if argv[:1] == ["--digests-of"] and len(argv) == 2:
        digests_of(pathlib.Path(argv[1]))
        return 0
    if argv[:1] == ["--digest"]:
        force_digest, argv = True, argv[1:]
    if len(argv) != 2:
        print("usage: compare.sh [--digest] <oracle> <answers> | compare.sh --digests-of <answers dir>", file=sys.stderr)
        return 2
    oracle_path, answers_path = (pathlib.Path(p) for p in argv)
    result_path = oracle_path if oracle_path.is_file() else oracle_path / "result.json"
    oracle_dir = result_path.parent
    result = read_json(result_path, once)
    commands = result.get("commands", [])
    names = [c.get("name") for c in commands]
    if not names or not all(isinstance(n, str) and NAME.fullmatch(n) for n in names) or len(set(names)) != len(names):
        unknown(f"{result_path} lists no commands, or a bad or repeated command name")
    oracle_commit = result.get("commit")
    if not isinstance(oracle_commit, str) or not HEX40.fullmatch(oracle_commit):
        unknown(f"{result_path} names no 40-hex commit")
    if (oracle_dir / "commit").is_file() and read_commit(oracle_dir / "commit") != oracle_commit:
        unknown(f"the oracle's result.json and its commit file name different commits")
    oracle_bytes = all((oracle_dir / f"{n}.{s}").is_file() for n in names for s in ("stdout", "stderr", "exit"))
    oracle = {}
    for command in commands:
        name = command["name"]
        if oracle_bytes:
            stdout = (oracle_dir / f"{name}.stdout").read_bytes()
            stderr = (oracle_dir / f"{name}.stderr").read_bytes()
            entry = bytes_entry(stdout, stderr, read_exit(oracle_dir / f"{name}.exit"))
            recorded = digest_entry(name, command, result_path)
            if entry["stdout"][:2] != recorded["stdout"][:2] or entry["stderr"][:2] != recorded["stderr"][:2] \
                    or entry["exit"] != recorded["exit"]:
                unknown(f"the oracle's {name} files do not match the digests in its result.json")
            oracle[name] = entry
        else:
            oracle[name] = digest_entry(name, command, result_path)
    answers, answer_commits, answers_digest = load_answers(answers_path)
    digest_mode = force_digest or not oracle_bytes or answers_digest
    print(f"oracle: {result.get('repo')} engine {result.get('engine', {}).get('version')} "
          f"({'bytes' if oracle_bytes else 'digests'}); answers: {'digests' if answers_digest else 'bytes'}; "
          f"mode: {'digest' if digest_mode else 'bytes'}")
    if not digest_mode:
        print(f"oracle commit {oracle_commit}")

    failures = 0
    for name in names:
        if name not in answers:
            failures += 1
            print(f"{name}: MISSING")
            continue
        answer = answers[name]
        if isinstance(answer, str):
            failures += 1
            print(f"{name}: {answer}")
            continue
        parts, details = [], []
        expected = oracle[name]
        for field in ("stdout", "stderr"):
            (esha, elen, edata), (asha, alen, adata) = expected[field], answer[field]
            if esha == asha and elen == alen:
                parts.append(f"{field} EQUAL ({elen} bytes)")
                continue
            failures += 1
            if digest_mode or edata is None or adata is None:
                parts.append(f"{field} DIFFERENT (oracle {elen} bytes, answer {alen} bytes)")
                continue
            offset = next((i for i, (a, b) in enumerate(zip(edata, adata)) if a != b), min(elen, alen))
            parts.append(f"{field} DIFFERENT at byte {offset} (oracle {elen} bytes, answer {alen} bytes)")
            details += [f"  {field} oracle: {context(edata, offset)}", f"  {field} answer: {context(adata, offset)}"]
        if expected["exit"] == answer["exit"]:
            parts.append(f"exit EQUAL ({expected['exit']})")
        else:
            failures += 1
            parts.append(f"exit DIFFERENT (oracle {expected['exit']}, answer {answer['exit']})")
        commit = answer_commits.get(name)
        if commit == oracle_commit:
            parts.append("commit EQUAL")
        else:
            failures += 1
            parts.append("commit DIFFERENT" if digest_mode else f"commit DIFFERENT (answer names {commit})")
        print(f"{name}: " + "; ".join(parts))
        for line in details:
            print(line)

    reasons = []
    # Exactly one second-build result for each compared command (a repeated key is refused as result.json is read): a
    # result for another command cannot stand in for a missing one.
    stability = result.get("stability")
    second = stability.get("secondBuildEqual") if isinstance(stability, dict) else None
    if not isinstance(second, dict) or not second:
        reasons.append("the oracle records no second fresh build")
    else:
        missing = [n for n in names if n not in second]
        if missing:
            reasons.append(f"the oracle's second fresh build has no result for {len(missing)} compared command(s): "
                           f"{', '.join(missing)}")
        others = sorted(n for n in second if n not in names)
        if others:
            reasons.append(f"the oracle's second fresh build has a result for {len(others)} command(s) it does not "
                           f"compare: {', '.join(others)}")
        unequal = [n for n in names if n in second and second[n] is not True]
        if unequal:
            reasons.append(f"the oracle's two fresh builds disagree on {len(unequal)} command(s): {', '.join(unequal)}")
    sample = (result.get("fixture") or {}).get("sample") or result.get("sample")
    if isinstance(sample, dict) and sample.get("state") != "OK":
        reasons.append(f"the sample is {sample.get('state')}: {sample.get('reason')}")
    elif not isinstance(sample, dict):
        reasons.append("the oracle names no generated sample (a fixed fixture: no symbol in a changed file is shown)")
    for reason in reasons:
        print(f"note: {reason}")
    verdict = "FAIL" if failures else ("UNKNOWN" if reasons else "PASS")
    print(f"SUMMARY: {len(names)} commands, {failures} field(s) or command(s) different or missing; {verdict}")
    return {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[verdict]


sys.exit(main(sys.argv[1:]))
PY
