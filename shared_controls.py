"""Runs each control of shared_controls.json: its edits of product code as an overlay, its tests, and what fails."""
import concurrent.futures, json, pathlib, re, subprocess, sys, tempfile, time

root = pathlib.Path(__file__).resolve().parent
envoy = root / "packages/envoy"
only = set(sys.argv[1:])


def run(control):
    lines = []
    with tempfile.TemporaryDirectory() as scratch:
        replaced = {}
        for number, edit in enumerate(control["edits"]):
            path = envoy / edit["file"]
            if "whole" in edit:
                replaced[str(path)] = str(root / edit["whole"])
                continue
            text = pathlib.Path(replaced.get(str(path), path)).read_text()
            if text.count(edit["old"]) != 1:
                return f"CONTROL {control['name']} NOT APPLIED {edit['file']}: {text.count(edit['old'])} places"
            changed = pathlib.Path(scratch, f"{number}.go")
            changed.write_text(text.replace(edit["old"], edit["new"]))
            replaced[str(path)] = str(changed)
        overlay = pathlib.Path(scratch, "overlay.json")
        overlay.write_text(json.dumps({"Replace": replaced}))
        began = time.monotonic()
        ran = subprocess.run(
            ["go", "-C", str(envoy), "test", "-overlay", str(overlay), "-json", f"-count={control.get('count', 1)}", f"-parallel={control.get('parallel', 4)}", f"-timeout={control.get('timeout', '600s')}", "-run", control["run"],
             *control["packages"]], capture_output=True, text=True)
    took = time.monotonic() - began
    ended, output, started, loose, slowest = {}, {}, set(), [], {}
    for line in ran.stdout.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        test = event.get("Test")
        if event.get("Action") == "run":
            started.add(test)
        if event.get("Action") == "output" and (not test or re.search(r"timed out|panic|in flight|barrier|still", event["Output"])):
            loose.append(event["Output"].rstrip()[:400])
        if event.get("Action") == "build-output":
            lines.append("  BUILD " + event.get("Output", "").rstrip()[:300])
        if test and event["Action"] in ("pass", "fail", "skip"):
            slowest[test] = max(slowest.get(test, 0), event.get("Elapsed", 0))
            ended[test] = "fail" if ended.get(test) == "fail" else event["Action"]
            if "/" not in test and (control.get("count") or event["Action"] == "fail" or event.get("Elapsed", 0) > 20):
                lines.append(f"  TRY {test} {event['Action']} {event.get('Elapsed')} s")
        elif test and event["Action"] == "output":
            output.setdefault(test, []).append(event["Output"])
    of = lambda action: sorted(test for test, was in ended.items() if was == action)
    failed, passed, skipped = of("fail"), of("pass"), of("skip")
    lines.append(f"CONTROL {control['name']} {'RED' if failed else 'GREEN'} exit {ran.returncode} failed {len(failed)} passed {len(passed)} skipped {len(skipped)} unfinished {sorted(started - set(ended))} seconds {took:.0f}")
    if took > 300:
        lines += ["  LOOSE " + line for line in loose[-60:]] + ["  STDERR " + line[:300] for line in ran.stderr.splitlines()[-20:]]
    for test in failed:
        text = "".join(output.get(test, []))
        messages = [m.strip() for m in re.findall(r"^\s+\S+_test\.go:\d+: .*(?:\n\s{8,}.*)*", text, flags=re.M) if "storetest: dispatch_test_run" not in m]
        lines.append(f"  FAIL {test}" + "".join("\n    " + m[:1500].replace("\n", "\n    ") for m in messages[:20]))
    lines.append("  PASS " + ", ".join(f"{test} ({slowest[test]:.0f}s)" for test in passed))
    return "\n".join(lines)


controls = [c for c in json.loads((root / "shared_controls.json").read_text()) if not only or c["name"] in only]
first = [c for c in controls if c["name"] == "first"]
for control in first:
    text = run(control)
    print(text, flush=True)
    if " GREEN " not in text:
        sys.exit("the first pass is red, so no control ran")
with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
    for text in pool.map(run, [c for c in controls if c not in first]):
        print(text, flush=True)
