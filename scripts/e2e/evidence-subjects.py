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
    refs = sorted({
        (entry_repo(check, entry), entry["kind"],
         str(entry["pull_request"]) if entry["kind"] == "pull_request" else entry["branch"])
        for check in checks
        for entry in check.get("compared_with") or []
        if entry["kind"] in {"pull_request", "branch"}
    })
    heads = {}
    for offset in range(0, len(refs), 25):
        batch = refs[offset:offset + 25]
        queries = []
        for index, (repo, kind, ref) in enumerate(batch):
            owner, name = map(json.dumps, repo.split("/", 1))
            if kind == "pull_request":
                field = f"pullRequest(number:{int(ref)}){{headRefOid state headRefName}}"
            else:
                field = f"ref(qualifiedName:{json.dumps('refs/heads/' + ref)}){{target{{oid}}}}"
            queries.append(f"r{index}:repository(owner:{owner},name:{name}){{{field}}}")
        data = command_json("gh", "api", "graphql", "-f", f"query={{{' '.join(queries)}}}")["data"]
        for index, (repo, kind, ref) in enumerate(batch):
            repository = data.get(f"r{index}")
            if not repository:
                continue
            if kind == "pull_request":
                value = repository.get("pullRequest")
                if value:
                    heads[f"{repo}#{ref}"] = {
                        "head": value["headRefOid"], "state": value["state"], "branch": value["headRefName"],
                    }
            else:
                value = repository.get("ref")
                if value:
                    heads[f"{repo}:{ref}"] = {"head": value["target"]["oid"], "state": "OPEN", "branch": ref}
    return heads


def difference(subject, github):
    if github is None or not github.get("head"):
        return {**subject, "type": "difference", "kind": "missing_github_head"}
    state = github.get("state", "OPEN")
    if state not in {"OPEN", "CLOSED", "MERGED"}:
        raise ValueError(f"unknown GitHub subject state {state!r}")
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
        entries = [entry for entry in check.get("compared_with") or []
                   if entry["kind"] in {"pull_request", "branch"}]
        context = {"check_id": check["block_id"], "sha256": check["sha256"], "when": check["when"]}
        standing = check.get("pass_stands") or {}
        if standing.get("answer") == "yes":
            yield {"type": "standing_pass", **context}
        if not entries or standing.get("reason") == "no_pull_request_on_branches":
            yield {"type": "difference", "kind": "no_subject", **context}
        seen = set()
        for entry in entries:
            repo = entry_repo(check, entry)
            pr = entry.get("pull_request")
            branch = entry.get("branch")
            head = entry["commit"] if pr is not None else entry["merge_commit"]
            key = repo, pr, head, branch if pr is None else None
            if key in seen:
                continue
            seen.add(key)
            ref = f"{repo}#{pr}" if pr is not None else f"{repo}:{branch}"
            github = heads.get(ref) if heads is not None else None
            if github is not None and not isinstance(github, dict):
                raise ValueError(f"invalid GitHub head record for {ref}")
            subject = {
                "type": "subject", **context, "repo": repo, "pr": pr, "head": head,
                "merged": pr is None or entry.get("merged", bool(github and github.get("state") == "MERGED")),
                "branch": branch or (github.get("branch") if github else None),
            }
            if heads is not None:
                subject["github_head"] = github.get("head") if github else None
                subject["github_state"] = github.get("state", "OPEN") if github else None
            yield subject
            if heads is not None:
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
            snapshot = None
        if snapshot is not None and not isinstance(snapshot, dict):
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
