import glob, re, subprocess, sys
import xml.etree.ElementTree as ET
D, H = sys.argv[1:3]; own = "/legion/scratch/tmp/tester/own"
want = []
for f in ("twobuild_agreements_test.go", "twobuild_decision_keeps_test.go"):
    want += re.findall(r"^func (Test\w+)\(", subprocess.run(["git", "-C", own, "show", f"{H}:packages/envoy/cmd/dispatch/{f}"], capture_output=True, text=True).stdout, re.M)
st, n, bad, sk, slow = {}, 0, [], 0, []
for p in glob.glob(f"{D}/**/test.xml", recursive=True):
    if "dispatch_twobuild_previous_test" not in p: continue
    for c in ET.parse(p).getroot().iter("testcase"):
        name = c.get("name"); b = c.find("failure") is not None or c.find("error") is not None; s = c.find("skipped") is not None
        if "/" not in name:
            n += 1
            if float(c.get("time") or 0) > 50: slow.append((name, c.get("time")))
        bad += [name] if b else []; sk += s
        if name in want: st[name] = "FAIL" if b else "skip" if s else "pass"
print(n, "tests; failed", bad, "; skipped", sk, "; over 50 s", slow)
for w in want: print("  ", st.get(w, "NOT RUN"), w)
ms = lambda x: float(re.match(r"[\d.]+", x)[0]) * (1 if x.endswith("ms") else .001 if x.endswith("µs") else 1000)
w, dead, builds = [], 0, set()
for p in glob.glob(f"{D}/**/dispatch_twobuild_previous_test/**/test.log", recursive=True):
    s = open(p, errors="replace").read(); dead += len(re.findall(r"40P01|deadlock detected", s))
    w += re.findall(r"twobuild_agreements_test\.go:\d+: .*?: (\d+) writes, (\d+) refused, the longest took (\S+)", s)
    builds |= set(re.findall(r"client of the previous build \((\w+)\)", s))
print("loads", len(w), "writes", sum(int(a) for a, _, _ in w), "refused", sum(int(b) for _, b, _ in w), "longest", round(max([ms(c) for *_, c in w] or [0])), "ms; deadlock lines", dead, "; older builds", builds)
