#!/usr/bin/env python3
"""Every literal-named subtest that the judge lets go, by class, over all rows.

    literals.py <workdir> <commits.txt> <programs.tsv> <judge output> <clone> [<results directory>]

compare.py takes its reading of a name from the scanner (names.py). This does not: it reads the
string literals that the Go files of each program pass to a call of Run, from the commit itself,
and asks of each reported subtest whose last part is such a literal whether both arms key it alike.
Where they do not, the name is let go, and it must be in a class that says why:

  expected       it must have a key and has none, so its row may not pass
  inside         the code computes a subtest it is in, so it runs with its parent
  computed       the code computes its last part, and the literal of that text is not its source:
                 the code computes a subtest around it too, so its whole name is computed; or the
                 literal is in another test, in another subtest, or in a function that this test's
                 file does not name
  unproven       its last part may come from that literal, so its row may not pass
  unsettled      the source does not settle it, so its row may not pass
  unknown        none of these: the judge has no reading of it

A literal counts for a program where a file that the program compiles holds it, the files of its
own packages and no others (meta/<commit>.<program>.<variant>.deps). It exits 1 where a class is
unknown, where a row passes with a name that is expected or unsettled, or where it read nothing."""

import collections
import os
import re
import subprocess
import sys

import names

# The tokens that say in which call of Run a piece of code stands. Strings and comments are read
# whole, so that a brace in one is none.
TOKEN = re.compile(rb"\.Run\(\s*(?P<name>\"(?:[^\"\\\n]|\\.)*\"|`[^`]*`)\s*,|(?P<run>\.Run\()|(?P<open>\{)|(?P<close>\})|"
                   rb"\"(?:[^\"\\\n]|\\.)*\"|`[^`]*`|'(?:[^'\\\n]|\\.)+'|//[^\n]*|/\*.*?\*/", re.S)
ROW = re.compile(r"(FAIL|INCOMPLETE|PASS) +([0-9a-f]{40}) +(\S+) +(\S+) ")
KEY = re.compile(r"[0-9a-f]{64}")
TEST = re.compile(r"(Test|Fuzz|Example|Benchmark)")
WORD = re.compile(rb"\w+")
FUNC = re.compile(rb"^func (?:\([^)]*\) )?(\w+)", re.M)


def inside_call(code):
    """Whether code that follows `.Run(` is still between the parentheses of that call."""
    depth = 1
    for c in code:
        depth += (c == 40) - (c == 41)
        if not depth:
            return False
    return True


def calls_of(body):
    """[(name, line, the function around it, the subtest around it)] for each call of Run that a
    string literal names. The subtest is None where no call of Run is around it, and "" where the
    code computes the name of the one that is."""
    starts = [(m.start(), m.group(1).decode()) for m in FUNC.finditer(body)]
    found, braces, waiting, since = [], [], None, 0
    for m in TOKEN.finditer(body):
        if m["name"] or m["run"]:
            waiting, since = names.spelled(m["name"].decode()) or "" if m["name"] else "", m.end()
            if m["name"]:
                function = [name for at, name in starts if at < m.start()]
                around = [run for run in braces if run is not None]
                found.append((waiting, body.count(b"\n", 0, m.start()) + 1, function[-1] if function else "", around[-1] if around else None))
        elif m["open"]:
            # A call given a function by its name has no body here, and the next brace is not its.
            braces.append(waiting if waiting is not None and inside_call(body[since:m.start()]) else None)
            waiting = None
        elif m["close"] and braces:
            braces.pop()
    return found


def literals_at(clone, commit, cache):
    """{path: (its calls_of, its tests, the words of a file that holds tests)} for each Go file."""
    listing = subprocess.check_output(["git", "-C", clone, "ls-tree", "-r", commit, "packages/envoy"], text=True)
    files = {}
    for line in listing.splitlines():
        head, path = line.split("\t", 1)
        if path.endswith(".go"):
            files[path] = head.split()[2]
    wanted = sorted(set(files.values()) - cache.keys())
    with subprocess.Popen(["git", "-C", clone, "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as batch:
        for blob in wanted:
            batch.stdin.write(blob.encode() + b"\n")
            batch.stdin.flush()
            size = int(batch.stdout.readline().split()[2])
            body = batch.stdout.read(size)
            batch.stdout.read(1)
            starts = [(m.start(), m.group(1).decode()) for m in FUNC.finditer(body)]
            cache[blob] = calls_of(body), {name for _, name in starts if TEST.match(name)}, {w.decode() for w in WORD.findall(body)} if any(TEST.match(n) for _, n in starts) else set()
    return {path: cache[blob] for path, blob in files.items()}


def lines(path):
    with open(path) as handle:
        return handle.read().splitlines()


def keys(path):
    return dict(line.split("\t", 1) for line in lines(path) if "\t" in line)


def main(workdir, commits, programs, judged, clone, results=None):
    results = results or os.path.join(workdir, "results")
    state = {m.group(2, 3, 4): m.group(1) for m in map(ROW.match, lines(judged)) if m}
    wrong, cache = [], {}
    count, rows, sites, example = collections.Counter(), collections.defaultdict(set), collections.defaultdict(set), {}
    read = 0
    for commit in (c for c in lines(commits) if c and c[0] != "#"):
        tree = literals_at(clone, commit, cache)
        for program, variant in (p.split("\t")[:2] for p in lines(programs) if p and p[0] != "#"):
            row = "%s/%s.%s" % (commit, program.removeprefix("./").replace("/", "_"), variant)
            spelled, callers = collections.defaultdict(list), {}
            for package in lines("%s/meta/%s.deps" % (workdir, row.replace("/", ".", 1))):
                _, directory, _, files, _ = package.split("\t")
                if not directory.startswith("/"):
                    for name in files.split("|"):
                        found, tests, words = tree.get(directory + "/" + name, ((), (), ()))
                        for test in tests:
                            callers[test] = words
                        for literal, line, function, around in found:
                            spelled[literal].append(("%s/%s:%d" % (directory, name, line), function, around))
            kept, fresh = keys("%s/%s.kept.keys" % (results, row)), keys("%s/%s.fresh.keys" % (results, row))
            scanned, refusals = set(), []
            for line in lines("%s/inventory/%s.subtests" % (workdir, row)):
                parts = line.split("\t")
                if len(parts) > 1 and parts[1].startswith("?"):
                    refusals.append(tuple((parts[1:] + ["", "", ""])[:4]))
                elif len(parts) > 1 and "/" in parts[1]:
                    scanned.add(parts[1])
            reported = set(re.findall(r'"Test": ?"((?:[^"\\]|\\.)*/(?:[^"\\]|\\.)*)"', "\n".join(lines("%s/inventory/%s.run.jsonl" % (workdir, row)))))
            reported = {__import__("json").loads('"%s"' % n) for n in reported}
            settled = names.settle(reported, scanned, refusals)
            read += 1
            for name in reported:
                parts = name.split("/")
                at = [s for i in range(1, len(parts)) for l in {"/".join(parts[i:]), names.unnumbered("/".join(parts[i:]))} for s in spelled.get(l, ())]
                if not at:
                    continue
                if KEY.fullmatch(kept.get(name, "")) and kept[name] == fresh.get(name):
                    count["keyed alike by both arms"] += 1
                    continue
                says, site, _ = settled.get(name, ("unknown", None, None))
                says = "expected" if says == "constant" else says
                if says == "computed":
                    parent = "/".join(parts[:-1])
                    while "/" in parent and parent not in settled:
                        parent = parent.rpartition("/")[0]
                    # The calls that can give a subtest of this parent this name: one in a subtest
                    # of the parent's own name, or one in no subtest, which is right below the test
                    # it is in, or below any that calls the function it is in.
                    last = names.unnumbered(parent.rpartition("/")[2])
                    mine = [s for s in at if s[1] == parts[0] or not TEST.match(s[1]) and s[1] in callers.get(parts[0], ())]
                    near = [s for s in mine if s[2] == last or s[2] is None and (s[1] != parts[0] or "/" not in parent)]
                    if settled.get(parent, ("",))[0] in ("computed", "inside"):
                        says = "computed, in a subtest whose name the code computes too"
                    elif near:
                        says, at = "unproven", near
                    else:
                        says = "computed, and the literal of that text is in %s" % (
                            "another subtest" if mine else "another test" if all(TEST.match(s[1]) for s in at) else "a function its file does not name")
                count[says] += 1
                rows[says].add((commit, program, variant))
                sites[says].add((at[0][0].rsplit(":", 1)[0], at[0][1], parts[-1]))
                example.setdefault(says, "%s %s %s %s, literal at %s, scanner %s" % (commit[:12], program, variant, name, at[0][0], site and site[1:]))
                passed = state.get((commit, program, variant)) == "PASS"
                if says == "unknown" or passed and says in ("expected", "unsettled", "unproven"):
                    wrong.append("%s: %s %s %s %s" % (says, commit[:12], program, variant, name))
    print("literals.py: %d row(s), %d Go file version(s) read" % (read, len(cache)))
    for says in sorted(count):
        passing = sum(state.get(r) == "PASS" for r in rows[says])
        print("%8d name(s) in %4d row(s), %4d of them passing, %4d site(s): %s" % (count[says], len(rows[says]), passing, len(sites[says]), says))
        if says in example:
            print("         for example %s" % example[says])
    for line in wrong[:20]:
        print("WRONG %s" % line)
    print("literals.py: %s: %d name(s) without a class that allows them" % ("FAIL" if wrong or not read else "PASS", len(wrong)))
    return 1 if wrong or not read else 0


if __name__ == "__main__":
    sys.exit(main(*sys.argv[1:]))
