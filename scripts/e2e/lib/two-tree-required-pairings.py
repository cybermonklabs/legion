#!/usr/bin/env python3
import json
import sys


def same_build(promised, observed):
    commit = promised.get("commit")
    contract = promised.get("contract")
    return bool(commit and contract) and commit == observed.get("commit") and str(contract) == str(observed.get("contract"))


def covers(promise, receipt):
    if receipt.get("status") != "pass" or receipt.get("row") != promise["row"]:
        return False
    if receipt.get("backend") not in promise.get("hosts", []):
        return False
    if not same_build(promise.get("server", {}), receipt.get("server", {})):
        return False
    if not same_build(promise.get("client", {}), receipt.get("client", {})):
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
        missing = [p for p in promises if not any(covers(p, receipt) for receipt in receipts)]
        for promise in missing:
            print(f"FAIL required-pairings: no exact-build/window receipt for {promise['row']} promise {promise.get('id', '<unnamed>')}: {promise.get('source', '<no source>')}", file=sys.stderr)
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
