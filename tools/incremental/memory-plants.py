"""Takes each part of A and B out, one at a time (INFRA-9656). Run in tools/incremental/engine, for a Job only."""
import os, re, subprocess, sys
I, E = os.path.abspath(".."), "/work/evidence"; O = I + "/observer"; N = I + "/engine"; W, A, S, P = O + "/src/world.rs", O + "/src/span.rs", N + "/src/start.rs", N + "/src/plugin.rs"
marks = (O, ["--test", "marks"]); all_of_it = (N, ["--test", "watched", "all_that_the_memory"]); stands = (N, ["--test", "watched", "what_stands"]); stands_for = (N, ["--test", "watched", "stands_for"])
X = "if was_none && !is_shown(&had.path) && is_none() {"
B = "of_it.all(|had| !had.closed && !had.moved && had.stamp.is_none_or(|(one, _)| one == stamp))"
G = """        let Some(target) = state.spans.span_of(unit).filter(|one| state.spans.crossed(*one).is_some()) else {
            return Vec::new();
        };
"""
plants = {
    "as-it-is": ([], (marks, all_of_it, stands, stands_for)),
    "A-there-now": ([(W, X, "let _ = &is_none; if was_none && !is_shown(&had.path) {")], (marks, all_of_it)),
    "A-the-shown-file-too": ([(W, X, "let _ = &is_shown; if was_none && is_none() {")], (marks, all_of_it)),
    "A-moved": ([(W, "**got == Some(Got::Absent)) && !had.moved;", "**got == Some(Got::Absent));")], (marks, all_of_it)),
    "A-found-counts-as-missed": ([(W, X, "if (was_none || true) && !is_shown(&had.path) && (is_none() || true) {")], (marks, all_of_it)),
    "A-a-directory-with-something-found": ([(W, "!found.iter().any(|at| below(at, path))", "!found.iter().any(|at| below(at, path)) || true")], (marks, all_of_it)),
    "A-through-a-link": ([(W, "answer::stat(&had.path, false).is_err_and(|error| error == ENOENT)", "answer::stat(&had.path, true).is_err_and(|error| error == ENOENT)")], (marks, all_of_it)),
    "A-another-programs-look": ([(P, "part.files = process.used_by(&ran.unit, &files, &programs);", "let _ = &programs;")], (all_of_it,)),
    "A-what-a-unit-beside-changed": ([(W, "beside.iter().collect::<BTreeSet<_>>()", "beside.iter().filter(|_| false).collect::<BTreeSet<_>>()")], (marks,)),
    "A-after-the-record": ([(W, G + "        let mut spans = ", G.replace("is_some()", "is_some() || true") + "        let mut spans = ")], (marks,)),
    "B-what-a-unit-beside-changed": ([(W, "!beside.contains(path) && is_same(path, stamp)", "(true || beside.contains(path)) && is_same(path, stamp)")], (marks,)),
    "B-after-the-record": ([(W, G + "        let Some((uses, _)) = ", G.replace("is_some()", "is_some() || true") + "        let Some((uses, _)) = ")], (marks,)),
    "A-nothing-missed": ([(P, "part.files = process.missed(&ran.unit, &files, &shown);", "let _ = files; part.files.clear();")], (all_of_it,)),
    "B-closed": ([(W, B, B.replace("!had.closed && ", ""))], (marks, stands)),
    "B-moved": ([(W, B, B.replace("!had.moved && ", ""))], (marks, stands)),
    "B-the-stamp-of-each-use": ([(W, B, B.replace("had.stamp.is_none_or(|(one, _)| one == stamp)", "had.stamp.is_none_or(|(one, _)| one == stamp || true)"))], (marks, stands)),
    "B-the-disk-now": ([(W, "answer::stamp(&there) == stamp)", "answer::stamp(&there) == stamp || true)")], (marks, stands)),
    "B-after-not-added": ([(P, "part.asked.append(&mut part.after);", "part.after.clear();")], (stands,)),
    "B-after-always-added": ([(P, "if !used_again.is_empty() {", "if !used_again.is_empty() || true {")], (stands,)),
    "what-stands-for-the-bytes-is-the-bytes": ([(P, "part.by.iter().map(whole).filter(has_bytes).collect();", "part.by.iter().map(whole).filter(|one| has_bytes(one) || true).collect();")], (stands_for,)),
    "B-nothing-used-again": ([(P, "part.files.extend(used_again);", "drop(used_again);")], (stands,)),
}
dull = []
only = set(sys.argv[1:])
for name, (edits, runs) in plants.items():
    if only and name not in only: continue
    was = {file: open(file).read() for file, _, _ in edits}; now = dict(was); wrong = None
    for file, old, new in edits:
        if now[file].count(old) != 1: wrong = f"{now[file].count(old)} places with {old!r}"
        now[file] = now[file].replace(old, new)
    if wrong: print(f"== plant {name}: UNKNOWN, {wrong}", flush=True); dull.append(name); continue
    for file, text in now.items(): open(file, "w").write(text)
    failed = 0
    for n, (cwd, words) in enumerate(runs):
        r = subprocess.run(["cargo", "test", "--no-fail-fast", *words], cwd=cwd, capture_output=True, text=True, env=os.environ)
        open(f"{E}/plant-{name}-{n}.log", "w").write(r.stdout + r.stderr)
        ends = re.findall(r"^test result: \w+\. (\d+) passed; (\d+) failed", r.stdout, re.M); n_all = sum(int(a) + int(b) for a, b in ends); bad = sorted(set(re.findall(r"^---- (\S+) stdout", r.stdout, re.M)))
        said = [l[:300] for l in (r.stdout + r.stderr).splitlines() if re.match(r"  left:| right:|assertion|thread .* panicked", l)]
        m = re.search(r"\n(\w+: \d+ of \d+ cases:\n(?:.+\n){1,8})", r.stdout)
        if m: said = [l[:220] for l in m[1].splitlines()]
        failed += len(bad)
        print(f"== plant {name} {words[-1]}: {n_all} tests ended, {sum(int(b) for _, b in ends)} failed {bad}" if n_all else f"== plant {name}: UNKNOWN, no test ended: {r.stderr[-900:]}", *said[:9], sep="\n   ", flush=True)
    if bool(failed) == (name == "as-it-is"): dull.append(name)
    for file, text in was.items(): open(file, "w").write(text)
print("== plants that nothing saw, or that could not be planted:", dull or "none", f"of {len(plants)}", flush=True)
sys.exit(bool(dull))
