#!/usr/bin/env python3
import json
import sys


def same_build(promised, build):
    commit = promised.get("commit")
    contract = promised.get("contract")
    return bool(commit and contract) and commit == build.get("commit") and str(contract) == str(build.get("contract"))


def observed(receipt):
    observations = receipt.get("observations") or {}
    if observations.get("schemaVersion") != 1:
        return None
    return observations


def ran(promised, observations):
    return any(same_build(promised, executable) for executable in observations.get("executables", []))


def lifecycle(promise, observations):
    expected = promise.get("expected_registration")
    events = observations.get("events", [])
    if expected == "accept":
        return any(
            event.get("kind") == "registration-outcome"
            and (event.get("data") or {}).get("outcome") == "accept"
            and (event.get("data") or {}).get("freshAcceptanceObserved") is True
            for event in events
        )
    if expected == "stale-refusal-relaunch":
        old = str(promise.get("client", {}).get("contract"))
        new = str(promise.get("server", {}).get("contract"))
        return any(
            event.get("kind") == "stale-plugin-relaunch"
            and str((event.get("data") or {}).get("pluginContract")) == old
            and str((event.get("data") or {}).get("daemonApiVersion")) == new
            for event in events
        )
    return False


def covers(promise, receipt):
    if receipt.get("status") != "pass" or receipt.get("row") != promise["row"] or receipt.get("controls"):
        return False
    if receipt.get("backend") not in promise.get("hosts", []):
        return False
    observations = observed(receipt)
    if observations is None:
        return False
    for side in ("server", "client"):
        if not same_build(promise.get(side, {}), receipt.get(side, {})) or not ran(promise.get(side, {}), observations):
            return False
    if not lifecycle(promise, observations):
        return False
    return any(
        resolution.get("id") == promise.get("id")
        and resolution.get("source") == promise.get("source")
        and bool(resolution.get("qualification"))
        for resolution in receipt.get("resolutions", [])
    )


def main():
    if len(sys.argv) != 3:
        print("usage: two-tree-required-pairings.py PAIRINGS RECEIPTS", file=sys.stderr)
        return 2
    try:
        with open(sys.argv[1], encoding="utf-8") as source:
            inventory = json.load(source)
        promises = inventory["promises"]
        if not isinstance(promises, list) or any(not isinstance(p.get("row"), str) or not p["row"] for p in promises):
            raise ValueError("promises must be an array whose objects have a nonempty row")
        with open(sys.argv[2], encoding="utf-8") as source:
            receipts = [json.loads(line) for line in source if line.strip()]
        missing = []
        for promise in promises:
            if promise.get("expected_registration") not in ("accept", "stale-refusal-relaunch"):
                print(f"UNKNOWN required-pairings: {promise['row']} promise {promise.get('id', '<unnamed>')} expects registration {promise.get('expected_registration')!r}, which no observation decides", file=sys.stderr)
                missing.append(promise)
            elif not any(covers(promise, receipt) for receipt in receipts):
                print(f"FAIL required-pairings: no exact-build/window receipt for {promise['row']} promise {promise.get('id', '<unnamed>')}: {promise.get('source', '<no source>')}", file=sys.stderr)
                missing.append(promise)
        unresolved = inventory.get("unresolved", [])
        for item in unresolved:
            print(f"UNKNOWN required-pairings: {item['what']}: {item['why']}", file=sys.stderr)
        if missing or unresolved:
            return 1
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        print(f"FAIL required-pairings: {error}", file=sys.stderr)
        return 2
    print(f"ok required-pairings: {len(promises)} source promises have exact-build/window receipts")
    return 0


if __name__ == "__main__":
    sys.exit(main())
