#!/usr/bin/env python3
"""Decide c-stored-equals-fresh (dispatch://INFRA-9656/artifact/verification-md) from the files
run.sh wrote.

The verdict follows the words of the check and nothing else.

  Pass: both runs hold every expected key, the two sets are identical, the analysed packages are as
  expected, and the fresh run analysed every package and read no summary.
  Fail: two keys differ, the kept run analysed a package outside the expected ones, the fresh run
  read a stored summary, or the fresh run did not analyse an expected package.
  Incomplete: a commit has no output, a run lacks an expected key, even where the two sets are
  equal, or a run has no trace. (With the document's general rule: also when an expected list is
  empty or cannot be made, or an item has no evidence.)

Nothing here reads testkeys' own report of its work. The expected names come from the test binary
of the commit: the names its -test.list prints and the names its own uncached run reports, with
check/subtestnames as the source-side list that says which of the reported names the source fixes
and which it computes. What each run analysed comes from the toolchain trace, and what it read from
the store from the open lines of that trace.

A name a run reports that is not expected is a finding, not a verdict: the check's three lists do
not name one. They are counted and named at the end.

Usage: compare.py WORKDIR COMMITS PROGRAMS [WINDOW]
"""

import ast
import json
import os
import re
import sys

W = sys.argv[1]
COMMITS = [c.strip() for c in open(sys.argv[2]) if c.strip() and not c.startswith("#")]
PROGRAMS = [l.rstrip("\n").split("\t") for l in open(sys.argv[3]) if l.strip() and not l.startswith("#")]
WINDOW = sys.argv[4] if len(sys.argv) > 4 else None

HEX64 = re.compile(r"^[0-9a-f]{64}$")
WRITTEN = re.compile(r"^([0-9a-f]{64})\.")


def slug(d):
    return d.removeprefix("./").replace("/", "_")


def plain(path):
    """The import path without go list's test decorations."""
    path = re.sub(r" \[[^]]*\]$", "", path)
    return path[: -len(".test")] if path.endswith(".test") else path


def read(path):
    try:
        with open(path) as f:
            return f.read()
    except OSError:
        return None


def status_of(path):
    return (read(path) or "").strip()


def keys_of(path):
    """name -> key or 'not reusable: ...', from a keys run's stdout."""
    text = read(path)
    if text is None:
        return None
    out = {}
    for line in text.splitlines():
        if line.startswith("group ") or "\t" not in line:
            continue
        name, value = line.split("\t", 1)
        out[name] = value
    return out


def trace_of(path, commit):
    """(packages type-checked, names opened, directories whose files were parsed, (name, digest)
    of each file parsed with no directory). To analyse is to parse or to type-check, so both count.
    A directory of the checkout is relative to its root.

    The tool parses every package by the base name of each file (internal/keys/load.go, which
    builds summary.File.Name with filepath.Base), so a parse line names no package: at the first
    commit of this window one run's trace holds 7,346 such lines over 1,173 packages, and
    os.path.dirname of such a name is the empty string, the directory of no package and so one
    outside every expected set, which is what the kept arm of control c2 failed on. The harness's
    own tracer (check/storedfresh/build-traced-testkeys.sh) records the SHA-256 of the bytes the
    parser was given beside the name, and the row places the pair among the files of the commit's
    tree. A line of a tracer that records no digest keeps an empty one, and the row says so."""
    text = read(path)
    if text is None:
        return None
    checked, opens, parsed, bare = {}, [], set(), []
    for line in text.splitlines():
        parts = line.split("\t")
        if parts[0] == "check" and len(parts) >= 3:
            checked.setdefault(plain(parts[1]), set()).add(parts[2])
        elif parts[0] == "parse" and len(parts) >= 2:
            name = parts[1].split("/trees/%s/" % commit)[-1]
            if "/" in name:
                parsed.add(os.path.dirname(name))
            else:
                bare.append((name, parts[2] if len(parts) >= 3 else ""))
        elif parts[0] == "open" and len(parts) >= 2:
            opens.append(parts[1])
    return checked, opens, parsed, bare


_digests = {}


def digest_index(workdir, commit):
    """(base name, SHA-256 in hexadecimal) -> the directories of the commit's tree that hold a file
    of that name and those bytes, from digests/<commit>.digests.tsv, which run.sh writes from the
    worktree of the commit (`sha256sum` over every .go file of the tree). None where that file is
    absent, so a row judged without it is incomplete rather than taken as clean."""
    if commit in _digests:
        return _digests[commit]
    text = read("%s/digests/%s.digests.tsv" % (workdir, commit))
    index = None
    if text is not None:
        index = {}
        for line in text.splitlines():
            digest, _, name = line.partition("  ")
            name = name.strip().removeprefix("./")
            if digest and name:
                index.setdefault((os.path.basename(name), digest), set()).add(os.path.dirname(name))
    _digests[commit] = index
    return index


def store_reads(opens, store):
    """The records a run read rather than wrote, by the recipe in check/trace/README.md."""
    store = os.path.realpath(store) + "/"
    written, reads = set(), []
    for name in opens:
        if not os.path.realpath(name).startswith(store):
            continue
        base = os.path.basename(name)
        m = WRITTEN.match(base)
        if m:
            written.add(m.group(1))
        elif HEX64.match(base) and base not in written:
            reads.append(name)
    return reads


def seconds_of(path):
    text = read(path) or ""
    m = re.search(r"; ([0-9.]+)s$", text, re.M)
    return m.group(1) if m else "?"


def listed_names(path):
    """The names the test binary's -test.list printed."""
    text = read(path)
    if text is None:
        return None
    out = []
    for line in text.splitlines():
        if not line or line.startswith(("ok ", "FAIL", "---", "PASS", "?   ", "#")):
            continue
        if re.fullmatch(r"[A-Za-z0-9_]+", line):
            out.append(line)
    return out


def run_names(path):
    """(reported, result) from the binary's own uncached run, through go tool test2json."""
    text = read(path)
    if text is None:
        return None, None
    reported, result = set(), {}
    for line in text.splitlines():
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except ValueError:
            continue
        name = event.get("Test")
        if not name:
            continue
        action = event.get("Action")
        if action == "run":
            reported.add(name)
        elif action in ("pass", "fail", "skip"):
            reported.add(name)
            result[name] = action
    return reported, result


def rewritten(name):
    """What testing.rewrite makes of a name, which is how the events of a run spell it."""
    out = []
    for r in name:
        if r.isspace():
            out.append("_")
        elif r.isprintable():
            out.append(r)
        else:
            code = ord(r)
            out.append({7: "\\a", 8: "\\b"}.get(code) or
                       ("\\x%02x" if code < 128 else "\\u%04x" if code < 65536 else "\\U%08x") % code)
    return "".join(out)


def literal_of(reason):
    """The name a refusal is of, where its expression is a string literal, else None. The scanner
    writes `reason: expression` and no reason of its own holds ": ", so the first one ends it; a
    literal can hold more."""
    expression = reason.partition(": ")[2]
    if expression[:1] == "`":
        return rewritten(expression[1:-1])
    if expression[:1] != '"':
        return None
    try:
        return rewritten(ast.literal_eval(expression))
    except (SyntaxError, ValueError):
        return None


def settle(reported, scanned, refusals):
    """{subtest name the run reports: (what the source says of it, the refusal that says so)}.

      constant   the source fixes the name, and every subtest it is in
      inside     the source fixes the name, and the code computes that of a subtest it is in
      computed   the code computes the name
      unsettled  the source does not say, or a refusal beside it leaves that open

    A name is settled at its own site. That is the refusal whose literal is the last part of the
    name, below the nearest test that the run reports. The scanner walks the body of a refused
    subtest as the test around it, so the site is recorded under that test or one above it, or
    under none where no test it follows reaches the call. A name with no literal of its own comes
    from the nearest refused test above it: from a site that computes a name, unless a place that
    names nothing, or a constant this cannot read, is refused there too."""
    under, literals, out = {}, {}, {}
    for refusal in refusals:
        under.setdefault(refusal[0][1:], []).append(refusal)
        literal = literal_of(refusal[2]) if refusal[3] == "constant" else None
        if literal is not None:
            literals.setdefault(literal, []).append(refusal)

    def of(name):
        if name in out:
            return out[name]
        if name in scanned:
            out[name] = ("constant", None)
            return out[name]
        parts = name.split("/")
        above = ["/".join(parts[:i]) for i in range(len(parts) - 1, 0, -1)]
        parent = next(a for a in above if "/" not in a or a in reported)
        last = name[len(parent) + 1:]
        # `testing` numbers a name it has given before: x, x#01.
        sites = [r for l in dict.fromkeys((last, re.sub(r"#\d\d+$", "", last))) for r in literals.get(l, ())
                 if not r[0][1:] or parent == r[0][1:] or parent.startswith(r[0][1:] + "/")]
        if sites:
            says, site = "constant", max(sites, key=lambda r: len(r[0]))
        else:
            near = next((under[a] for a in above if a in under), [])
            site = near[0] if near else None
            making = [r for r in near if r[3] == "computed"]
            blind = [r for r in near if r[3] not in ("computed", "constant")
                     or (r[3] == "constant" and literal_of(r[2]) is None)]
            says = "computed" if making and not blind else "unsettled"
            site = (blind or making or [site])[0]
        if "/" in parent:
            around = of(parent)[0]
            if around == "unsettled":
                says = "unsettled"
            elif around in ("computed", "inside") and says == "constant":
                says = "inside"
        out[name] = (says, site)
        return out[name]

    for name in reported:
        of(name)
    return out


def subtest_names(path):
    """(the constant names the source fixes, the refusals) from the harness's copy of
    check/subtestnames (subtestnames-kind.patch). A refusal is (the test it is under, where it is,
    why, and what the source says of the name: `constant`, `computed` or `opaque`, which is a
    refused place that is no call of Run and so names nothing)."""
    text = read(path)
    if text is None:
        return None, None
    names, refusals = [], []
    for line in text.splitlines():
        parts = line.split("\t")
        if len(parts) < 2:
            continue
        if parts[1].startswith("?"):
            refusals.append(tuple((parts[1:] + ["", "", ""])[:4]))
        else:
            names.append(parts[1])
    return names, refusals


def packages_of(path):
    """ImportPath -> (dir, deps, files, ignored) from go list -deps -test; None unless it exited 0.
    A directory of the checkout is relative to its root, so a package of the module cache is the one
    with an absolute directory. files are those this build compiles or embeds, the test files of a
    test variant among them; ignored are those its build constraints leave out."""
    text = read(path)
    if text is None or status_of(path + ".status") != "0":
        return None
    out = {}
    for line in text.splitlines():
        parts = line.split("\t")
        if len(parts) != 5:
            return None
        out[parts[0]] = (parts[1], parts[2].split(), *({f for f in p.split("|") if f} for p in parts[3:]))
    return out or None


HERE = os.path.dirname(os.path.abspath(__file__))
# The label and filter lists of the window. The self-test gives its own fixture through these.
LABELS_DIR = os.environ.get("SF_LABELS", os.path.join(HERE, "labels"))
FILTERS_DIR = os.environ.get("SF_FILTERS", os.path.join(HERE, "filters"))


def targets_of(commit):
    """(program, variant) -> the public targets that run it at this commit, from labels/."""
    out = {}
    text = read("%s/%s.labels.tsv" % (LABELS_DIR, commit))
    if text is None:
        return None
    for line in text.splitlines():
        parts = line.split("\t")
        if len(parts) >= 3 and parts[0]:
            out[(parts[0], parts[1])] = parts[2].split()
    return out or None


def filters_of(commit):
    """label -> (-test.run, -test.skip, why it has none) from filters/, written by filters.py."""
    out = {}
    text = read("%s/%s.filters.tsv" % (FILTERS_DIR, commit))
    if text is None:
        return None
    for line in text.splitlines():
        parts = (line.split("\t") + ["", "", ""])[:4]
        if parts[0]:
            out[parts[0]] = (parts[1], parts[2], parts[3])
    return out or None


def selected(names, targets, filters):
    """(the names those targets declare they run, the targets that answered for none of them).

    A target runs the names its `-test.run` matches and its `-test.skip` does not, as go test
    matches them: an unanchored search over the name. A target with no declared filter answers for
    nothing, and is named, so a row that uses it is incomplete rather than guessed at."""
    taken, blind = set(), []
    for target in targets:
        entry = filters.get(target)
        if entry is None or entry[2] or not entry[0]:
            blind.append(target if entry is None else "%s (%s)" % (target, entry[2] or "no filter"))
            continue
        run, skip = re.compile(entry[0]), re.compile(entry[1]) if entry[1] else None
        for name in names:
            if run.search(name) and not (skip and skip.search(name)):
                taken.add(name)
    return taken, blind


verdicts = []
findings = {"extra": 0, "unresolved": 0, "computed": 0, "skipped": 0, "inherited": 0}
extra_examples, unresolved_examples = [], []
computed_examples, skipped_examples = [], []
quiet_sites = {}
spared_shown = []
missing_rows = []


def say(commit, program, variant, verdict, line):
    verdicts.append(verdict)
    print("%-10s %s %-46s %-12s %s" % (verdict, commit, program, variant, line))


targets_by_commit = {commit: targets_of(commit) for commit in COMMITS}
filters_by_commit = {commit: filters_of(commit) for commit in COMMITS}


for index, commit in enumerate(COMMITS):
    for program, variant in PROGRAMS:
        base = "%s/results/%s/%s.%s" % (W, commit, slug(program), variant)
        inv = "%s/inventory/%s/%s.%s" % (W, commit, slug(program), variant)
        notes, bad, incomplete = [], [], []

        kept, fresh = keys_of(base + ".kept.keys"), keys_of(base + ".fresh.keys")
        kept_trace = trace_of(base + ".kept.trace", commit)
        fresh_trace = trace_of(base + ".fresh.trace", commit)
        if kept is None or fresh is None:
            incomplete.append("a run has no output")
        for arm in ("kept", "fresh"):
            st = status_of(base + "." + arm + ".status")
            if st != "0":
                last = ((read(base + "." + arm + ".log") or "").strip().splitlines() or ["no message"])[-1]
                incomplete.append("the %s run exited %s: %s" % (arm, st or "?", last[:200]))
        if kept_trace is None or fresh_trace is None:
            incomplete.append("a run has no trace")
        else:
            for arm, tr in (("kept", kept_trace), ("read-nothing", fresh_trace)):
                if not tr[0] and not tr[1]:
                    incomplete.append("the %s run's trace is empty" % arm)

        # ------------------------------------------------ the expected names, from outside testkeys
        listed = listed_names(inv + ".list")
        reported, result = run_names(inv + ".run.jsonl")
        scanned, refusals = subtest_names(inv + ".subtests")
        expected = set()
        refused_parents = set()
        if listed is None or status_of(inv + ".list.status") != "0":
            incomplete.append("no -test.list for this program: %s"
                              % (((read(inv + ".list.err") or read(inv + ".build.out") or "").strip().splitlines() or ["no message"])[-1][:200]))
            listed = None
        if scanned is None or status_of(inv + ".subtests.status") != "0":
            incomplete.append("check/subtestnames gave no list: %s"
                              % (((read(inv + ".subtests.err") or "").strip().splitlines() or ["no message"])[-1][:200]))
            scanned = None
        run_status = status_of(inv + ".run.status")
        if reported is None or run_status not in ("0", "1"):
            incomplete.append("no executed reference run for this program (exit %s): %s"
                              % (run_status or "?", ((read(inv + ".run.err") or "").strip().splitlines() or ["no message"])[-1][:200]))
            reported = None
        runfrom = (read(inv + ".runfrom") or "").strip()
        if runfrom and runfrom != commit:
            findings["inherited"] += 1
            notes.append("the executed reference is the run of the byte-identical binary at %s" % runfrom)

        # No list stands in for -test.list: names taken from the executed run would leave out
        # exactly the tests that no run executed, so a program that cannot be listed is incomplete.
        # The expected tests of a variant are not everything the tagged binary lists: they are
        # what the targets that use that variant declare they run ("in each build variant that a
        # target uses"), so the listed names are narrowed by those targets' own filters. A row
        # whose targets are not all answered for is incomplete and names them, rather than being
        # judged against a guess.
        if listed is not None and reported is not None and scanned is not None:
            refused_parents = {r[0][1:] for r in refusals if r and r[0][1:]}
            top_listed = {n for n in listed if n.startswith(("Test", "Fuzz", "Example"))}
            targets = (targets_by_commit.get(commit) or {}).get((program, variant))
            if targets is None:
                incomplete.append("no label list for this program at this commit, so the tests its "
                                  "targets run cannot be named")
                top_listed = set()
            elif targets:
                filters = filters_by_commit.get(commit)
                if filters is None:
                    incomplete.append("no filters/%s.filters.tsv, so what its targets run is unread" % commit)
                    top_listed = set()
                else:
                    taken, blind = selected(top_listed, targets, filters)
                    if blind:
                        incomplete.append("%d target(s) of this program declare no filter, so its "
                                          "expected tests cannot be made: %s" % (len(blind), blind[:3]))
                    left_out = len(top_listed) - len(taken)
                    notes.append("%d of %d listed test(s) are run by its %d target(s); %d are left "
                                 "out by their filters" % (len(taken), len(top_listed), len(targets), left_out))
                    top_listed = taken
            else:
                notes.append("no test target runs this program, so every listed test is expected")
            # An example without output is compiled and listed but never run; one with output runs.
            expected_top = {n for n in top_listed if not n.startswith("Example")} | \
                           {n for n in top_listed if n.startswith("Example") and n in reported}
            never_ran = sorted(n for n in expected_top if n not in reported)
            if never_ran:
                incomplete.append("the reference run reports no event for %d listed test(s): %s"
                                  % (len(never_ran), never_ran[:5]))
            skipped = sorted(n for n in expected_top if result.get(n) == "skip")
            if skipped:
                findings["skipped"] += len(skipped)
                skipped_examples.extend((commit, program, variant, n) for n in skipped[:3])
            scanned_sub = {n for n in scanned if "/" in n}
            reported_sub = {n for n in reported if "/" in n}
            mine = lambda n: n.split("/")[0] in expected_top
            # The run gives the names and the source says what each is. A refusal is therefore an
            # answer about a name that the run reports, and never by itself a reason that the row
            # has none: one that no reported name comes from decides nothing, and the output lists
            # it with its site and its reason.
            here = [r for r in refusals if not r[0][1:] or mine(r[0][1:])]
            unsaid = [r for r in here if r[3] not in ("constant", "computed", "opaque")]
            if unsaid:
                incomplete.append("%d refusal(s) of the scanner do not say whether the name is "
                                  "constant: %s" % (len(unsaid), unsaid[:2]))
            settled = settle({n for n in reported_sub if mine(n)}, scanned_sub, refusals)
            by_kind = {}
            for name, (says, site) in sorted(settled.items()):
                where = "%s at %s (%s)" % (site[0][1:] or "no known test", site[1], site[2]) if site else ""
                by_kind.setdefault(says, []).append((name, where))
            expected_sub = {n for n, _ in by_kind.get("constant", [])}
            expected = expected_top | expected_sub
            silent = sorted(n for n in scanned_sub - reported_sub if mine(n))
            if silent:
                incomplete.append("the reference run reports no event for %d constant-named "
                                  "subtest(s) of the source: %s" % (len(silent), silent[:5]))
            inside = [(n, w) for n, w in by_kind.get("inside", [])
                      if any(got is None or not HEX64.match(str(got.get(n, ""))) for got in (kept, fresh))]
            if inside:
                incomplete.append("%d constant-named subtest(s) have no key, inside a subtest whose "
                                  "name the code computes: %s" % (len(inside), inside[:3]))
            computed = by_kind.get("computed", [])
            if computed:
                findings["computed"] += len(computed)
                computed_examples.extend((commit, program, variant, name, site)
                                         for name, site in computed[:3])
                notes.append("the run reports %d subtest(s) whose name the source computes, each "
                             "at the site the scanner refused: %s" % (len(computed), computed[:3]))
            unsettled = [(n, w or "under no refusal of the scanner") for n, w in by_kind.get("unsettled", [])]
            if unsettled:
                incomplete.append("%d reported subtest(s) are no constant name of the scanner and "
                                  "no site shows that the code computes them: %s"
                                  % (len(unsettled), unsettled[:3]))
            spoke = {site for _, site in settled.values() if site}
            quiet = [r for r in here if r[3] == "constant" and r not in spoke]
            if quiet:
                notes.append("%d constant name(s) that the scanner refuses are reported by no run" % len(quiet))
                for r in quiet:
                    quiet_sites.setdefault((commit, r[1], r[0][1:] or "no known test", r[2]), []).append((program, variant))
            notes.append("expected %d (top %d, subtests %d); refusals %d; the run reported %d name(s)"
                         % (len(expected), len(expected_top), len(expected_sub), len(refusals), len(reported)))
        else:
            incomplete.append("the expected list cannot be made")

        # ------------------------------------------------ the keys
        if kept is not None and fresh is not None and expected:
            for arm, got in (("kept", kept), ("read-nothing", fresh)):
                missing = sorted(n for n in expected if n not in got)
                if missing:
                    incomplete.append("the %s run lacks %d expected key(s): %s" % (arm, len(missing), missing[:5]))
                unkeyed = sorted(n for n in expected if n in got and got[n].startswith("not reusable"))
                if unkeyed:
                    incomplete.append("the %s run gives %d expected name(s) no key: %s" % (arm, len(unkeyed), unkeyed[:5]))
            # The scanner refuses a registration it cannot decide, and then every name under that
            # test is one neither side can settle from the source: such a key is unresolved. A key
            # under a test the scanner did decide is a name that no run reports.
            unexpected = sorted(n for n in set(kept) | set(fresh) if n not in expected)
            unresolved = [n for n in unexpected if any("/".join(n.split("/")[:i]) in refused_parents for i in range(1, n.count("/") + 1))]
            extra = [n for n in unexpected if n not in unresolved]
            for kind, names, examples in (("unresolved", unresolved, unresolved_examples), ("extra", extra, extra_examples)):
                if names:
                    findings[kind] += len(names)
                    examples.extend((commit, program, variant, n) for n in names[:3])
            if unresolved:
                notes.append("%d name(s) keyed under a test whose names the scanner refuses: %s" % (len(unresolved), unresolved[:3]))
            if extra:
                notes.append("%d name(s) keyed that the scanner decides and no run reports: %s" % (len(extra), extra[:3]))
        if kept is not None and fresh is not None:
            differ = sorted(n for n in set(kept) | set(fresh) if kept.get(n) != fresh.get(n))
            if differ:
                bad.append("%d key(s) differ: %s" % (len(differ), [(n, kept.get(n), fresh.get(n)) for n in differ[:3]]))
            else:
                notes.append("%d keys equal" % len(kept))

        # ------------------------------------------------ what each arm analysed, from the trace
        deps_of = lambda c: packages_of("%s/meta/%s.%s.%s.deps" % (W, c, slug(program), variant))
        pkgs = deps_of(commit)
        before = deps_of(COMMITS[index - 1]) if index > 0 else {}
        changed_files = read("%s/meta/%s.changed-files" % (W, commit))
        if pkgs is None or before is None or changed_files is None:
            incomplete.append("no go list -deps package list or no diff for the expected analysis")
        elif kept_trace is not None and fresh_trace is not None:
            # A package changed where the diff names one of its own files, or where its files or its
            # directory are not those of the commit before: a file added or removed, a module moved.
            # Its embedded files are its files as its source is. A test file belongs to the test
            # variant alone, and a file that go list names nowhere, such as BUILD.bazel, to no
            # package, so a kept run that analyses a package for either did needless work. must
            # holds what this build compiles or embeds; changed adds what its constraints leave out.
            diff = set(changed_files.splitlines())

            def moved(p, *columns):
                if p not in before:
                    return True
                return pkgs[p][0] != before[p][0] or any(
                    pkgs[p][i] != before[p][i] or any(pkgs[p][0] + "/" + f in diff for f in pkgs[p][i]) for i in columns)

            # <path>.test is the main package go generates: it has no file of the repository.
            sources = [p for p in pkgs if index > 0 and not p.endswith(".test")]
            must = {p for p in sources if moved(p, 2)}
            changed = {p for p in sources if moved(p, 2, 3)}
            # A dependant names what it imports by import path: a dep list holds `<path>`, never
            # the `<path> [<path>.test]` variant of the same source. A commit that changes only a
            # package's test files leaves the changed set holding that variant alone, so the
            # relation is read on plain import paths; on the decorated name it finds no dependant
            # at all (internal/dispatch/store race at 8b32ef72e32: 1 changed package, 50 packages
            # whose dep list names store, 49 of them read as outside).
            changed_plain = {plain(p) for p in changed}
            upper = changed | {p for p, v in pkgs.items() if changed_plain & {plain(d) for d in v[1]}}
            # What the commit's own file lists say each run must analyse, never what a run did. A
            # package of the checkout with no file this build compiles or embeds has no source to
            # parse or type-check: a directory whose only Go files are external test files lists
            # its own import path with no files at all, and the package a run analyses is the
            # external test one, `<path>_test [<path>.test]`, which the list names with its files.
            # A directory with both kinds lists both, and both are expected. `<path>.test`, the
            # main package go generates, is left out as it is left out of the changed set: its one
            # file is a generated file of the build cache, not of the repository, and its plain
            # name is the package under test's, so keeping it would expect that package even where
            # the directory holds no file of it.
            own = {plain(p) for p, v in pkgs.items()
                   if not v[0].startswith("/") and v[2] and not p.endswith(".test")}
            lower_plain = {plain(p) for p in changed}
            upper_plain = {plain(p) for p in upper}
            analysed = set(kept_trace[0])
            fresh_analysed = set(fresh_trace[0])
            if index > 0:
                allowed_dirs = {pkgs[p][0] for p in upper}
                # The check asks for a trace that names the package of each parse. The tool parses
                # every file by its base name (internal/keys/load.go), so the harness's tracer
                # records the SHA-256 of the bytes it parsed beside that name, and the pair names
                # one file of the commit's tree, and so one package. The judge infers nothing: a
                # parse the pair cannot place -- no digest, a digest of no file of the tree, or one
                # file of that name and those bytes in a package inside the changed set and another
                # outside it -- leaves the row incomplete.
                digests = digest_index(W, commit)
                parsed_outside, unplaced, placed = set(), [], 0
                if digests is None:
                    incomplete.append("no digests/%s.digests.tsv, so the package of each parsed file is unread" % commit)
                else:
                    for name, digest in kept_trace[3]:
                        where = digests.get((name, digest))
                        if not where:
                            unplaced.append(name if digest else name + " (no digest: a tracer that does not record the bytes)")
                        elif where <= allowed_dirs:
                            placed += 1
                        elif where & allowed_dirs:
                            unplaced.append("%s (in %d package(s), inside and outside)" % (name, len(where)))
                        else:
                            parsed_outside |= where
                if unplaced:
                    incomplete.append("the kept run parsed %d file(s) whose package the trace does not "
                                      "place: %s" % (len(unplaced), sorted(set(unplaced))[:5]))
                outside = sorted(analysed - upper_plain) + sorted((kept_trace[2] | parsed_outside) - allowed_dirs)
                if outside:
                    bad.append("the kept run analysed %d package(s) or directory(ies) outside the changed ones and their dependants: %s"
                               % (len(outside), outside[:5]))
                notes.append("files parsed by base name in the kept run: %d, of them %d placed in the changed packages and their dependants"
                             % (len(kept_trace[3]), placed))
                unanalysed = sorted({plain(p) for p in must} - analysed)
                if unanalysed:
                    bad.append("the kept run did not type-check %d changed package(s): %s" % (len(unanalysed), unanalysed[:5]))
                spared = sorted(own - upper_plain)
                by_fresh = len(set(spared) & fresh_analysed)
                by_kept = len(set(spared) & analysed)
                notes.append("own packages outside the changed set and its dependants: %d, of them the read-nothing run type-checked %d and the kept run %d"
                             % (len(spared), by_fresh, by_kept))
                if spared and by_fresh > 0 and by_kept == 0:
                    spared_shown.append((commit, program, variant, len(spared), by_fresh))
            missed = sorted(own - fresh_analysed)
            if missed:
                bad.append("the read-nothing run did not type-check %d own package(s): %s" % (len(missed), missed[:5]))
            notes.append("kept type-checked %d (changed %d, changed+dependants %d); read-nothing type-checked %d (own %d)"
                         % (len(analysed), len(lower_plain), len(upper_plain), len(fresh_analysed), len(own)))
            notes.append("files parsed by bare name in the read-nothing run: %d" % len(fresh_trace[3]))

        # ------------------------------------------------ the stored records each arm read
        if fresh_trace is not None:
            store = (read(base + ".fresh.store") or "").strip()
            if not store:
                incomplete.append("the read-nothing run recorded no store directory")
            else:
                reads = store_reads(fresh_trace[1], store)
                if reads:
                    bad.append("the read-nothing run read %d stored record(s): %s" % (len(reads), reads[:3]))
        if kept_trace is not None and index > 0:
            store = (read(base + ".kept.store") or "").strip()
            got = store_reads(kept_trace[1], store) if store else []
            notes.append("the kept run read %d stored record(s)" % len(got))

        notes.append("%ss kept, %ss read-nothing" % (seconds_of(base + ".kept.log"), seconds_of(base + ".fresh.log")))
        verdict = "FAIL" if bad else ("INCOMPLETE" if incomplete else "PASS")
        say(commit, program, variant, verdict, "; ".join(bad + incomplete + notes))

print()

# ---------------------------------------------------------------- the conditions on the commits
conditions = []
if WINDOW:
    rows = {}
    for line in open(WINDOW):
        if not line.strip() or line.startswith("#"):
            continue
        parts = line.rstrip("\n").split("\t")
        rows[parts[0]] = parts[1:]
    body = [c for c in COMMITS if len(rows.get(c, [])) > 0 and rows[c][0] == "body-only"]
    types = [c for c in COMMITS if len(rows.get(c, [])) > 1 and rows[c][1] == "type-change"]
    missing_rows = [c for c in COMMITS if c not in rows]
    if missing_rows:
        conditions.append(("INCOMPLETE", "window.tsv has no row for %d commit(s): %s" % (len(missing_rows), missing_rows)))
    conditions.append(("PASS" if body else "FAIL", "commits whose whole diff is function bodies: %s" % (body or "none")))
    conditions.append(("PASS" if types else "FAIL", "commits that change a type: %s" % (types or "none")))
else:
    conditions.append(("INCOMPLETE", "no window.tsv, so the body-only and type-change conditions have no evidence"))
if spared_shown:
    first = spared_shown[0]
    conditions.append(("PASS", "commits that leave a package outside the changed packages and their dependants, which the read-nothing run analysed and the kept run did not: %d; first %s %s %s (%d outside, %d of them analysed by the read-nothing run, 0 by the kept run)"
                       % (len({s[0] for s in spared_shown}), first[0], first[1], first[2], first[3], first[4])))
else:
    # A condition no row could be judged against is not disproved; it has no evidence. Only a run
    # in which every row was judged, and none of them showed this, is a failure of the check.
    blind = sum(1 for v in verdicts if v != "PASS")
    if blind:
        conditions.append(("INCOMPLETE", "no commit showed a package left outside the changed "
                           "packages and their dependants, and %d of %d row(s) could not be judged, "
                           "so this condition has no evidence either way" % (blind, len(verdicts))))
    else:
        conditions.append(("FAIL", "no commit left a package outside the changed packages and "
                           "their dependants that the read-nothing run analysed and the kept run did not"))

for state, line in conditions:
    print("%-10s %s" % (state, line))

# ---------------------------------------------------------------- the findings, which decide nothing
print()
print("findings (the check's three lists name none of these, so none of them decides a verdict):")
print("  names keyed that the scanner decides and no run reports: %d, for example %s" % (findings["extra"], extra_examples[:3]))
print("  names keyed under a test whose names the scanner refuses, so unresolved: %d, for example %s" % (findings["unresolved"], unresolved_examples[:3]))
print("  subtests the executed run reports under a refusal of the scanner, with its site: %d, for example %s" % (findings["computed"], computed_examples[:3]))
print("  constant names the scanner refuses that no reported name comes from: %d site(s)" % len(quiet_sites))
for (at_commit, where, test, why), rows in sorted(quiet_sites.items())[:5]:
    print("    %s %s %s (%s) in %d row(s), first %s %s"
          % (at_commit[:12], where, test, why, len(rows), rows[0][0], rows[0][1]))
print("  tests that skipped themselves in the reference run: %d, for example %s" % (findings["skipped"], skipped_examples[:3]))
print("  programs whose executed reference was inherited from a byte-identical binary: %d" % findings["inherited"])

counts = {}
for v in verdicts:
    counts[v] = counts.get(v, 0) + 1
for state, _ in conditions:
    counts[state] = counts.get(state, 0) + 1
print()
print("c-stored-equals-fresh: %d commits x %d programs = %d expected rows, %d judged; %s"
      % (len(COMMITS), len(PROGRAMS), len(COMMITS) * len(PROGRAMS), len(verdicts),
         ", ".join("%s %d" % (k, counts[k]) for k in sorted(counts))))
if not verdicts:
    print("c-stored-equals-fresh: INCOMPLETE: this run judged nothing, so it is no pass")
    sys.exit(2)
if counts.get("FAIL"):
    print("c-stored-equals-fresh: FAIL")
elif counts.get("INCOMPLETE"):
    print("c-stored-equals-fresh: INCOMPLETE")
else:
    print("c-stored-equals-fresh: PASS")
sys.exit(1 if counts.get("FAIL") or counts.get("INCOMPLETE") else 0)
