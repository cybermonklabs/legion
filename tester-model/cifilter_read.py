"""Read a bep.json of the ci job's filtered command over formal_model_dispatch_fence (v36 required CI).

Usage: python3 cifilter_read.py <bep.json> passed|none
passed: the head; bep.json must hold a testResult for T with status PASSED, not cachedLocally and
        not cachedRemotely (run in that job, not answered from a cache).
none:   the control (T manual, or T not small); bep.json must hold no testResult for T, and the build
        must not have failed for another reason (buildFinished exit NO_TESTS_FOUND, or SUCCESS with
        no test), else the control could not run.
Prints the command line Bazel parsed, T's configured tags, each testResult and the build's exit.
"""
import json
import sys

T = "//packages/envoy/internal/dispatch/legion/fencemodel:formal_model_dispatch_fence"
path, want = sys.argv[1], sys.argv[2]
results, finished, cmdline, configured, aborted = [], None, None, [], []
for n, line in enumerate(open(path), 1):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    i = e.get("id", {})
    if "structuredCommandLine" in i and i["structuredCommandLine"].get("commandLineLabel") == "original":
        cmdline = [c for s in e["structuredCommandLine"].get("sections", []) for c in s.get("chunkList", {}).get("chunk", [])]
    if "optionsParsed" in e:
        print(f"bep.json:{n}: explicitCmdLine {e['optionsParsed'].get('explicitCmdLine')}")
    if i.get("targetConfigured", {}).get("label", "").removeprefix("@@") == T:
        configured.append((n, e.get("configured", {}).get("tag"), e.get("configured", {}).get("testSize")))
    if i.get("testResult", {}).get("label", "").removeprefix("@@") == T:
        r = e.get("testResult", {})
        results.append((n, r.get("status"), r.get("cachedLocally"), r.get("executionInfo", {}).get("cachedRemotely"),
                        r.get("executionInfo", {}).get("strategy"), r.get("testAttemptDuration")))
    if "aborted" in e and T in json.dumps(i):
        aborted.append((n, e["aborted"]))
    if "buildFinished" in i:
        done = e.get("finished", {})
        finished = (n, done.get("exitCode"), done.get("overallSuccess"))
if cmdline:
    print("original command line:", " ".join(cmdline))
for n, tags, size in configured:
    print(f"bep.json:{n}: targetConfigured {T} tag={tags} testSize={size}")
for n, a in aborted:
    print(f"bep.json:{n}: aborted {a}")
for n, status, local, remote, strategy, dur in results:
    print(f"bep.json:{n}: testResult {T} status={status} cachedLocally={local} cachedRemotely={remote} strategy={strategy} testAttemptDuration={dur}")
print(f"bep.json:{finished[0]}: buildFinished exitCode={finished[1]} overallSuccess={finished[2]}" if finished else "no buildFinished event")
code = (finished[1] or {}).get("name") if finished else None
if want == "passed":
    ok = len(results) >= 1 and all(r[1] == "PASSED" and not r[2] and not r[3] for r in results)
    print("RESULT", "PASS: a PASSED result of T that no cache answered" if ok else "FAIL")
elif want == "none":
    if results:
        ok = False
        print("RESULT control NOT caught: bep.json holds a test result for T")
    elif finished is not None and code in ("NO_TESTS_FOUND", "SUCCESS") and all(a.get("reason") == "SKIPPED" for _, a in aborted):
        ok = True
        print(f"RESULT control CAUGHT: bep.json holds no test result for T (build exit {code})")
    else:
        ok = False
        print(f"RESULT could not run: no result, but the build ended {code} or T was aborted")
else:
    sys.exit("want: passed or none")
sys.exit(0 if ok else 1)
