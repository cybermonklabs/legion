"""List the Dispatch subjects for evidence checks and report GitHub head differences."""

import argparse
import json
from pathlib import Path
import subprocess
import sys

DEFAULT_REPO = "cybermonklabs/legion"


def command_json(*command):
    response = subprocess.run(command, capture_output=True, text=True, check=True)
    return json.loads(response.stdout)


def entry_repo(check, entry):
    return entry.get("repo") or check.get("repo") or DEFAULT_REPO


def live_heads(checks):
    pull_requests = sorted({
        (entry_repo(check, entry), entry["pull_request"])
        for check in checks
        for entry in check.get("compared_with") or []
        if entry["kind"] == "pull_request"
    })
    heads = {}
    for offset in range(0, len(pull_requests), 25):
        batch = pull_requests[offset:offset + 25]
        queries = []
        for index, (repo, pr) in enumerate(batch):
            owner, name = map(json.dumps, repo.split("/", 1))
            queries.append(
                f"r{index}:repository(owner:{owner},name:{name})"
                f"{{pullRequest(number:{int(pr)}){{headRefOid state headRefName}}}}"
            )
        data = command_json("gh", "api", "graphql", "-f", f"query={{{' '.join(queries)}}}")["data"]
        for index, (repo, pr) in enumerate(batch):
            repository = data[f"r{index}"]
            value = repository and repository["pullRequest"]
            if not value:
                raise ValueError(f"GitHub did not return {repo}#{pr}")
            heads[f"{repo}#{pr}"] = {
                "head": value["headRefOid"], "state": value["state"], "branch": value["headRefName"],
            }
    return heads


def difference(subject, github):
    state = github["state"]
    if state not in {"OPEN", "CLOSED", "MERGED"}:
        raise ValueError(f"unknown GitHub pull request state {state!r}")
    if state == "CLOSED":
        kind = "closed_unmerged_subject"
    elif github["head"] == subject["head"]:
        return None
    elif state == "MERGED":
        kind = "merged_head_mismatch"
    else:
        kind = "stale_head"
    return {
        **subject,
        "type": "difference",
        "kind": kind,
        "dispatch_head": subject["head"],
        "github_head": github["head"],
    }


def rows(checks, heads):
    for check in checks:
        entries = check.get("compared_with") or []
        context = {"check_id": check["block_id"], "sha256": check["sha256"], "when": check["when"]}
        if not entries or (check.get("pass_stands") or {}).get("reason") == "no_pull_request_on_branches":
            yield {"type": "difference", "kind": "no_subject", **context}
        for entry in entries:
            repo = entry_repo(check, entry)
            if entry["kind"] == "branch":
                yield {
                    "type": "subject", **context, "repo": repo, "pr": None,
                    "head": entry["merge_commit"], "merged": True, "branch": entry["branch"],
                }
            elif entry["kind"] == "pull_request":
                pr = entry["pull_request"]
                github = heads.get(f"{repo}#{pr}")
                if github is not None and not isinstance(github, dict):
                    raise ValueError(f"invalid GitHub head record for {repo}#{pr}")
                branch = entry.get("branch") or (github.get("branch") if github else None)
                merged = entry.get("merged", bool(github and github["state"] == "MERGED"))
                subject = {
                    "type": "subject", **context, "repo": repo, "pr": pr,
                    "head": entry["commit"], "merged": merged, "branch": branch,
                }
                yield subject
                if github is not None:
                    row = difference(subject, github)
                    if row:
                        yield row


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--results", type=Path, help="Dispatch results JSON file")
    source.add_argument("--live", action="store_true", help="read results from Dispatch")
    heads = parser.add_mutually_exclusive_group()
    heads.add_argument("--heads", type=Path, help="GitHub head snapshot JSON file")
    heads.add_argument("--live-heads", action="store_true", help="look up pull requests on GitHub")
    parser.add_argument("--checks-for", metavar="HEAD", help="print only check IDs for this Dispatch head")
    args = parser.parse_args()

    try:
        if args.live:
            results = command_json("dispatch", "results", "--issue", "INFRA-3570", "--json")
        else:
            results = json.loads(args.results.read_text(encoding="utf-8"))
        checks = results["checks"]
        if args.live_heads:
            snapshot = live_heads(checks)
        elif args.heads:
            snapshot = json.loads(args.heads.read_text(encoding="utf-8"))
        else:
            snapshot = {}
        if not isinstance(snapshot, dict):
            raise ValueError("GitHub heads must be a JSON object")
        output = list(rows(checks, snapshot))
    except subprocess.CalledProcessError as exc:
        print(f"{parser.prog}: {exc}: {exc.stderr.strip()}", file=sys.stderr)
        return 2
    except (OSError, KeyError, TypeError, ValueError) as exc:
        print(f"{parser.prog}: {exc}", file=sys.stderr)
        return 2

    if args.checks_for is not None:
        for check in dict.fromkeys(row["check_id"] for row in output
                                   if row["type"] == "subject" and row["head"] == args.checks_for):
            print(check)
    else:
        for row in output:
            print(json.dumps(row))
    return 0


if __name__ == "__main__":
    sys.exit(main())
