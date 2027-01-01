mb_oom_counts() {
	local root=${MB_TEST_OOM_ROOT:-} cgroup file n
	cgroup=$(awk -F: '$1 == "0" && $2 == "" { print $3; exit }' "$root/proc/self/cgroup") || cgroup=
	for file in "$root/proc/vmstat" "$root/sys/fs/cgroup$cgroup/memory.events"; do
		n=$(awk '$1 == "oom_kill" { print $2; exit }' "$file" 2>/dev/null) || n=
		if [[ $n =~ ^(0|[1-9][0-9]*)$ ]]; then printf '%s ' "$n"; else printf 'null '; fi
	done
	printf '\n'
}

mb_failed_verdict() {
	python3 -I -S -B - "$@" <<'PY'
import hashlib
import json
import os
import stat
import sys
from pathlib import Path
from urllib.parse import unquote, urlsplit

out, work = map(Path, sys.argv[1:3])
exit_code = int(sys.argv[3])
logs, output_base = (Path(p).resolve() if p else None for p in sys.argv[4:6])
labels = (out / "share").read_text().splitlines()
kinds = {line.split()[-1]: line.split()[0] for line in (out / "label-kinds").read_text().splitlines()}
targets = {label: {"summaries": {}, "builds": {}, "attempts": {}, "aborted": False} for label in labels}
actions = {}


def option_key(options):
    ignored = {"build_event_json_file", "build_event_binary_file", "build_event_text_file",
               "repository_cache", "disk_cache", "remote_cache", "remote_executor", "bes_backend",
               "credential_helper", "google_credentials", "google_default_credentials",
               "tls_client_certificate", "tls_client_key", "tls_certificate", "invocation_id"}
    stable = []
    deleted = []
    for option in options:
        name, value = option["optionName"], option.get("optionValue", "")
        if name in ignored or name.endswith(("_header", "_headers")):
            continue
        if name == "build_metadata" and value.partition("=")[0] in {"BASE_SHA", "COMMIT_SHA", "REPO_URL"}:
            continue
        if name == "repo_env" and value.partition("=")[0] in {"LEGION_BASE_SHA", "LEGION_BASE_SNAPSHOTS", "REGISTRY_BASE_SHA", "REGISTRY_HEAD_SHA"}:
            continue
        if name == "deleted_packages":
            deleted.extend(item for item in value.split(",") if item)
        stable.append([name, value])
    encoded = json.dumps(stable, ensure_ascii=False, separators=(",", ":")).encode()
    return ["sha256:" + hashlib.sha256(encoded).hexdigest()], deleted


def action_id(action):
    return action.get("primaryOutput", ""), action.get("label", ""), config_id(action)


def config_id(event_id):
    return event_id.get("configuration", {}).get("id", "")


log_limit = 8 * 1024 * 1024


def local_log(output, root, fallback=None, limit=log_limit):
    if root is None:
        return None
    uri = urlsplit(output.get("uri", ""))
    if uri.scheme == "file" and not uri.netloc:
        path = Path(unquote(uri.path))
    elif uri.scheme == "bytestream":
        path = fallback
    else:
        return None
    if path is None or not path.is_absolute():
        return None
    try:
        path = path.resolve(strict=True)
        if not path.is_relative_to(root):
            return None
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as f:
            if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
                return None
            data = f.read(limit + 1)
        if uri.scheme == "bytestream":
            tail = uri.path.rsplit("/", 2)
            if len(tail) != 3 or not tail[2].isdigit():
                return None
            if int(tail[2]) != len(data) or tail[1] != hashlib.sha256(data).hexdigest():
                return None
        return data
    except OSError:
        return None


def failed_build(completed, children):
    failure = completed.get("failureDetail", {})
    categories = [(name, data) for name, data in failure.items() if name != "message"]
    if len(categories) != 1:
        return {}
    name, data = categories[0]
    code = data.get("code")
    result = {"class": f"{name}.{code}" if code else name, "exit": data.get("spawnExitCode", 0)}
    for child in children:
        if "actionCompleted" not in child:
            continue
        action = actions.get(action_id(child["actionCompleted"]), {})
        if action.get("success") or not action.get("stderr"):
            continue
        text = local_log(action["stderr"], output_base)
        if text:
            result["log"] = next((line.strip()[:500] for line in text.decode(errors="replace").splitlines() if line.strip()), "")
            break
    return result


canonical = None
started = finished = ended = False
with (out / "bep.json").open() as stream:
    for line in stream:
        if not line.strip():
            continue
        if ended:
            raise ValueError("Bazel wrote data after lastMessage")
        event = json.loads(line)
        event_id = event.get("id", {})
        ended = event.get("lastMessage", False)
        if "started" in event:
            if started or event["started"].get("command") != "test":
                raise ValueError("unexpected Bazel invocation")
            started = True
        if "finished" in event:
            if finished or event["finished"].get("exitCode", {}).get("code") != exit_code:
                raise ValueError("Bazel exit differs from the event stream")
            finished = True
        command = event.get("structuredCommandLine", {})
        if command.get("commandLineLabel") == "canonical":
            if canonical is not None:
                raise ValueError("multiple canonical Bazel command lines")
            sections = [section["optionList"]["option"] for section in command.get("sections", [])
                        if section.get("sectionLabel") == "command options"]
            if len(sections) != 1:
                raise ValueError("missing canonical Bazel command options")
            canonical = option_key(sections[0])
        if "actionCompleted" in event_id and "action" in event:
            actions[action_id(event_id["actionCompleted"])] = event["action"]
        for kind in ("targetConfigured", "targetCompleted", "testSummary", "testResult"):
            identifier = event_id.get(kind)
            if not identifier or identifier.get("aspect"):
                continue
            label = identifier.get("label", "").removeprefix("@@")
            target = targets.get(label)
            if target is None:
                continue
            if "aborted" in event:
                target["aborted"] = True
            elif kind == "targetCompleted" and "completed" in event:
                target["builds"].setdefault(config_id(identifier), []).append((event["completed"], event.get("children", [])))
            elif kind == "testSummary" and "testSummary" in event:
                target["summaries"].setdefault(config_id(identifier), []).append(event["testSummary"])
            elif kind == "testResult" and "testResult" in event:
                attempts = target["attempts"].setdefault(config_id(identifier), {})
                coordinates = tuple(identifier.get(key, 0) for key in ("run", "shard", "attempt"))
                if min(coordinates) < 1 or coordinates in attempts:
                    target["aborted"] = True
                attempts[coordinates] = event["testResult"]

if canonical is None or not (started and finished and ended):
    raise ValueError("Bazel did not write a complete invocation and canonical command line")

records = []
outputs = work / "outputs"
outputs.mkdir()
failed_statuses = {"FAILED", "FLAKY", "TIMEOUT", "REMOTE_FAILURE"}


def write_failed_logs(label, attempts, index):
    pkg, name = label[2:].split(":", 1)
    test_dir = logs / pkg / name
    remaining, captured = log_limit, []
    for cfg in sorted(attempts):
        results = attempts[cfg]
        coordinates = sorted(results)
        run_count = max(run for run, _, _ in coordinates)
        shard_count = max(shard for _, shard, _ in coordinates)
        last_attempt = {(run, shard): number for run, shard, number in coordinates}
        for run, shard, number in coordinates:
            attempt = results[run, shard, number]
            if attempt.get("status") != "FAILED":
                continue
            names = [entry for entry in attempt.get("testActionOutput", []) if entry.get("name") == "test.log"]
            if len(names) != 1:
                return
            directories = []
            if shard_count > 1:
                directories.append(f"shard_{shard}_of_{shard_count}")
            if run_count > 1:
                directories.append(f"run_{run}_of_{run_count}")
            attempt_dir = test_dir / "_".join(directories)
            if number == last_attempt[run, shard]:
                fallback = attempt_dir / "test.log"
            else:
                fallback = attempt_dir / "test_attempts" / f"attempt_{number}.log"
            data = local_log(names[0], logs, fallback, remaining)
            if data is None or len(data) > remaining:
                return
            captured.append(data)
            remaining -= len(data)
    for ordinal, data in enumerate(captured, 1):
        stem = outputs / f"{index}-{ordinal}"
        stem.with_suffix(".label").write_text(label + "\n")
        stem.with_suffix(".log").write_bytes(data)


for label, state in targets.items():
    builds, summaries, attempts = (state[key] for key in ("builds", "summaries", "attempts"))
    failed = [(build, children) for results in builds.values() for build, children in results if not build.get("success")]
    statuses = {summary.get("overallStatus", "") for results in summaries.values() for summary in results}
    attempt_statuses = {attempt.get("status", "") for rs in attempts.values() for attempt in rs.values()}
    reasons = []
    if any(summary.get("overallStatus") == "PASSED" and
           any(attempt.get("status") != "PASSED" or attempt.get("executionInfo", {}).get("exitCode", 0) != 0
               for attempt in attempts.get(cfg, {}).values())
           for cfg, results in summaries.items() for summary in results):
        reasons.append("a passing summary has a failed or unreadable attempt")
        statuses.add("FLAKY")
    statuses |= attempt_statuses & failed_statuses
    failure = None
    status = "PASSED"
    if failed:
        status = "FAILED_TO_BUILD"
        failure = failed_build(*failed[0]) if len(failed) == 1 else {}
    elif statuses & failed_statuses:
        status = next(s for s in ("TIMEOUT", "REMOTE_FAILURE", "FLAKY", "FAILED") if s in statuses)
    if state["aborted"] or not builds or any(len(results) != 1 for results in builds.values()):
        reasons.append("the target has an aborted, missing or repeated build result")
    if kinds[label].endswith("_test"):
        needed = {cfg for cfg, results in builds.items() if any(build.get("success") for build, _ in results)}
        if not needed.issubset(summaries) or any(len(results) != 1 for results in summaries.values()) or statuses - failed_statuses - {"PASSED"}:
            reasons.append("the target has a missing, repeated or inconclusive test result")
        if any(len(attempts.get(cfg, {})) != int(results[0].get("totalRunCount", 0)) or not attempts.get(cfg)
               for cfg, results in summaries.items()):
            reasons.append("the summaries do not account for the recorded test attempts")
        if attempt_statuses - failed_statuses - {"PASSED"}:
            reasons.append("an attempt has no readable result")
    if status == "FAILED" and logs is not None and not reasons:
        write_failed_logs(label, attempts, len(records) + 1)
    outcome = "FAIL" if status != "PASSED" else ("INCOMPLETE" if reasons else "PASS")
    entry = {"label": label, "outcome": outcome, "status": status, "complete": not reasons, "reasons": reasons}
    if failure is not None:
        entry["failure"] = failure
    records.append(entry)

options, deleted = canonical
if not any(target["outcome"] == "FAIL" for target in records):
    raise ValueError("the failed Bazel run records no failed target")
verdict = {"outcome": "FAIL", "complete": all(target["complete"] for target in records),
           "targets": records, "options": options, "deleted_packages": deleted}
(work / "verdict.json").write_text(json.dumps(verdict) + "\n")
PY
}

mb_failed_targets() {
	local work writer label entry n=0 targets query tools deleted machine_after cgroup_after
	local -a flags=() labels=() query_flags=() entries=()
	[[ -n ${MB_WRITER_URL:-} && ${MB_WRITER_SHA256:-} =~ ^[0-9a-f]{64}$ ]] || return 1
	work=$(mktemp -d "$RUNNER_TEMP/mb-failure.XXXXXX") || return 1
	writer=$work/merge-bot-check
	curl -fsSL --max-time 300 -o "$work/writer.tgz" "$MB_WRITER_URL" || return 1
	printf '%s  %s\n' "$MB_WRITER_SHA256" "$work/writer.tgz" | sha256sum --check --status || return 1
	tar -xOzf "$work/writer.tgz" merge-bot-check >"$writer" && chmod 700 "$writer" || return 1
	for entry in "${executed_entries[@]}"; do entries+=(--entry "$entry"); done
	if ((${#entries[@]})); then
		"$writer" executed-inputs --workspace "$PWD" "${entries[@]}" --out "$work/executed.json" || return 1
	else
		printf '{"Files":[],"Data":[],"Tools":[]}\n' >"$work/executed.json" || return 1
	fi
	mb_failed_verdict "$out" "$work" "$exit_code" "$testlogs" "$output_base" || return 1
	mkdir "$work/inputs" || return 1
	targets=$(jq -er '.targets[] | select(.outcome == "FAIL") | .label' "$work/verdict.json") || return 1
	deleted=$(jq -r '.deleted_packages | join(",")' "$work/verdict.json") || return 1
	if [[ -n $deleted ]]; then query_flags+=(--deleted_packages="$deleted"); fi
	while IFS= read -r label; do
		labels+=("\"$label\"")
		n=$((n+1))
		printf 'let t = "%s" in kind("source file", deps($t)) + buildfiles(deps($t))\n' "$label" >"$work/query" || return 1
		bazel query "${query_flags[@]}" --query_file="$work/query" --output=label >"$work/input-labels" || return 1
		if ! grep -Eq '^(@@)?//[^:]*:.+' "$work/input-labels"; then
			printf 'merge-bot: Bazel listed no workspace inputs for %s\n' "$label" >&2
			return 1
		fi
		{ printf '%s\n' "$label" && cat "$work/input-labels"; } >"$work/inputs/$n.txt" || return 1
	done <<<"$targets"
	printf 'set(%s)\n' "${labels[*]}" >"$work/query" || return 1
	bazel query "${query_flags[@]}" --query_file="$work/query" --output=streamed_jsonproto \
		--noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=tags,local >"$work/rules.jsonl" || return 1
	query="let t = set(${labels[*]}) in let d = deps(\$t) in \$t intersect rdeps(\$d, filter('^(@@)?//:tree$', \$d))"
	bazel query "${query_flags[@]}" --output=label "$query" >"$work/tree" || return 1
	tools=$(jq -r '[.Tools[]? | @json] | join(" ")' "$work/executed.json") || return 1
	if [[ -n $tools ]]; then
		query="let t = set($tools) in kind(\"source file\", deps(\$t)) + buildfiles(deps(\$t))"
		bazel query "${query_flags[@]}" --output=label "$query" >"$work/tools" || return 1
		flags+=(--tools "$work/tools")
	fi
	read -r machine_after cgroup_after <<<"$oom_after"
	jq -n --argjson m0 "$machine_before" --argjson m1 "$machine_after" --argjson c0 "$cgroup_before" --argjson c1 "$cgroup_after" \
		'{vmstat: {before: $m0, after: $m1}, cgroup: {before: $c0, after: $c1}}' >"$work/oom.json" || return 1
	"$writer" failed-targets --workspace "$PWD" --verdict "$work/verdict.json" --inputs "$work/inputs" \
		--executed "$work/executed.json" --rules "$work/rules.jsonl" --outputs "$work/outputs" --tree "$work/tree" \
		--oom-kills "$work/oom.json" "${flags[@]}" --out "$out/failed-targets.json"
}
