#!/usr/bin/env bash
# forced-go.sh: one forced-mode run of named Go tests (INFRA-8089), whose exit
# status says what the named tests did. `go test` alone exits 1 on a build
# failure too; this wrapper reads the output to choose its status.
#
# Usage, from the module directory of the tree under test (e.g. packages/daemon):
#   forced-go.sh [-race] [-timeout <d>] [-plant <file>]... <package> <Test>[/<subtest>]...
#
# It runs, with stdout and stderr captured together:
#   go test -json -count=1 -v -timeout <d, default 10m> -run <pattern> [-race] [-overlay <json>] ./<package>/
# With -race it also sets CGO_ENABLED=1. The command goes to stderr.
#
# The native run is kept (v2). After go ends, stderr also gets, in order: one
# line "forced-go: native stream <bytes> bytes, sha256 <hex>:", the whole
# captured go stream byte for byte, and a last line "forced-go: native exit
# <n>" with go's own exit status. A caller that keeps stderr keeps both. In
# replay (below) the stream is the replay file, so only the exit line is
# written: "forced-go: native exit <n>" from FORCED_GO_EXIT, or "none".
#
# Names and the -run pattern. Go splits -run at each "/" and matches each level
# on its own, so the pattern has one part per level, each name regex-escaped:
#   TestA TestB              -> '^(TestA|TestB)$'
#   TestP/sub_1 TestP/sub_2  -> '^(TestP)$/^(sub_1|sub_2)$'
# Name each subtest as `go test -v` prints it; a space is read as "_", as Go
# itself rewrites it. All names of a call must share everything before their
# last "/": a call that mixes parents, or mixes a top-level name with a
# subtest name, is refused with status 2 before go runs.
#
# Plants (-plant <file>, repeatable). Each non-empty line of a plant file has
# three TAB-separated fields:
#   <path relative to the module directory> TAB <anchor> TAB <Go text>
# The Go text is inserted as new lines after the one line of that file that
# holds the anchor (literal text, matched against the file as it is in the
# tree). In the Go text, \n is a newline and \t a tab; no other escape exists
# (in a Go string literal, write "\x0a" for a newline). Plant lines that name
# the same file are all matched against that file's original lines and
# applied to one copy. Refused with status 2 before go runs, each problem
# found named on its own line: an anchor that is not in exactly one line of
# its file (with the file, the anchor and the count), a line without exactly
# three fields, an empty path or anchor, an absolute path, a file that cannot
# be read, a plant file with no plant lines.
# After each insertion the copy gets a line directive,
#   //line <absolute original path>:<number of the next original line>
# so every original line keeps its number in compile errors, panics and
# t.Error output. The copies live in a `mktemp -d` directory, passed to go as
#   -overlay <json>  ({"Replace": {"<absolute original path>": "<copy>"}})
# so one command text plants the same forcing in a base tree and in a head
# tree. The tree itself is never written. The temp directory is removed on
# exit.
#
# Status, read from the Output text of every event (build output included);
# a line that is not a JSON event is read as plain output text. Exclusions are
# read from the whole run, not only from the named tests: a build failure
# (a build-fail event, "[build failed]", "[setup failed]"), a panic or a
# runtime fatal error (a line starting "panic: " or "fatal error: ", Go's
# timeout alarm among them), a "--- SKIP" of any test, and "no tests to run".
#   1  a named test printed "--- FAIL: <name> " (a subtest's line is indented),
#      with no exclusion in the run and a known native exit other than 0. That
#      test's output (events whose Test is <name> or starts with "<name>/")
#      is printed first; it names the failing line.
#   0  every named test printed "--- PASS: <name> ", no named test failed,
#      no exclusion is in the run, and go itself exited 0.
#   2  every other case: an exclusion, a native exit that is not known (in
#      replay, with no FORCED_GO_EXIT; checked before a failure or a pass can
#      count), a named test that printed neither line, a pass with a native
#      exit other than 0, a failure with a native exit of 0, no go on PATH, a
#      plant anchor not found exactly once, bad arguments.
# It prints one line per named test with what it saw (pass, fail, skip or
# none), then a last line "forced-go: exit <n>: <reason>".
#
# Replay seam (for the fixtures of forced-go_test.sh): when the environment
# variable FORCED_GO_EVENTS=<file> is set, go is not run and need not be on
# PATH. The file is read as the captured combined stdout and stderr of a
# `go test -json` run, FORCED_GO_EXIT (when set) as that run's native exit
# status, and the status is decided from them as above. The argument and
# plant checks still apply.

tmp=$(mktemp -d "${TMPDIR:-/tmp}/forced-go.XXXXXX") || {
	echo 'forced-go: exit 2: cannot make a temp directory'
	exit 2
}
trap 'rm -rf -- "$tmp"' EXIT
trap 'exit 2' HUP INT TERM

if ! command -v python3 >/dev/null 2>&1; then
	echo 'forced-go: exit 2: no python3 on PATH'
	exit 2
fi

# The program writes its status to $tmp/status as its last act, so a crash
# (whose exit status would be 1) can never read as a failing test.
python3 - "$tmp" "$@" <<'PY'
import hashlib
import json
import os
import re
import shlex
import shutil
import subprocess
import sys

TMP = sys.argv[1]
ARGS = sys.argv[2:]
USAGE = ("usage: forced-go.sh [-race] [-timeout <d>] [-plant <file>]... "
         "<package> <Test>[/<subtest>]...")
STATUS_LINE = re.compile(r"^[ \t]*--- (PASS|FAIL|SKIP): (.*)$")
TIMEOUT_PANIC = re.compile(r"^panic: test timed out after \S+")
CRASH = re.compile(r"^(panic|fatal error): ")


class Refuse(Exception):
    """Ends the run with status 2 and this reason."""


def say(line):
    print(f"forced-go: {line}", flush=True)


def write_block(text):
    if text:
        sys.stdout.write(text if text.endswith("\n") else text + "\n")


def parse(argv):
    race, timeout, plants = False, "10m", []
    i = 0
    while i < len(argv):
        a = argv[i]
        if a == "-race":
            race = True
            i += 1
        elif a in ("-timeout", "-plant"):
            if i + 1 >= len(argv):
                raise Refuse(f"{a} needs a value; {USAGE}")
            if a == "-timeout":
                timeout = argv[i + 1]
            else:
                plants.append(argv[i + 1])
            i += 2
        elif a.startswith("-"):
            raise Refuse(f"unknown option {a}; {USAGE}")
        else:
            break
    rest = argv[i:]
    if len(rest) < 2:
        raise Refuse(f"a package and at least one test name are needed; {USAGE}")
    return race, timeout, plants, rest[0], rest[1:]


def quote_meta(s):
    # The characters Go's regexp.QuoteMeta escapes.
    return re.sub(r"([\\.+*?()|\[\]{}^$])", r"\\\1", s)


def run_pattern(names):
    """Returns the -run pattern for names, which share all but their last level."""
    for n in names:
        if "" in n.split("/"):
            raise Refuse(f"test name {n!r} has an empty level")
    parents = []
    for n in names:
        parent = n.rsplit("/", 1)[0] if "/" in n else ""
        if parent not in parents:
            parents.append(parent)
    if len(parents) > 1:
        shown = ", ".join(p or "(top level)" for p in parents)
        raise Refuse("the names must all be top-level tests or all subtests of "
                     f"one parent; they mix parents: {shown}")
    levels = [f"^({quote_meta(p)})$" for p in parents[0].split("/")] if parents[0] else []
    lasts = "|".join(quote_meta(n.rsplit("/", 1)[-1]) for n in names)
    return "/".join(levels + [f"^({lasts})$"])


def logical_cwd():
    # The directory as go itself names it (os.Getwd prefers a valid $PWD), so
    # an overlay key matches the path go reads even under a symlinked tree.
    pwd = os.environ.get("PWD", "")
    if os.path.isabs(pwd):
        try:
            if os.path.samefile(pwd, "."):
                return pwd
        except OSError:
            pass
    return os.getcwd()


def unescape(text):
    return re.sub(r"\\[nt]", lambda m: "\n" if m.group(0) == "\\n" else "\t", text)


def plant(plant_files):
    """Writes the planted copies and the overlay; returns its path or None."""
    cwd = logical_cwd()
    targets = {}  # absolute original path -> [(rel path, anchor, text, where)]
    problems = []
    for pf in plant_files:
        try:
            with open(pf, encoding="utf-8") as f:
                data = f.read()
        except (OSError, UnicodeDecodeError) as e:
            raise Refuse(f"cannot read plant file {pf}: {e}")
        if data.strip("\r\n") == "":
            problems.append(f"{pf}: the plant file has no plant lines")
        for no, line in enumerate(data.split("\n"), 1):
            line = line.removesuffix("\r")
            if line == "":
                continue
            where = f"{pf}:{no}"
            fields = line.split("\t")
            if len(fields) != 3:
                problems.append(f"{where}: want 3 TAB-separated fields "
                                f"(path, anchor, Go text), got {len(fields)}")
                continue
            rel, anchor, text = fields
            if rel == "" or anchor == "":
                problems.append(f"{where}: the path and the anchor must not be empty")
                continue
            if os.path.isabs(rel):
                problems.append(f"{where}: path {rel} must be relative to the module directory")
                continue
            path = os.path.normpath(os.path.join(cwd, rel))
            targets.setdefault(path, []).append((rel, anchor, unescape(text), where))
    copies = {}
    for n, (path, plants) in enumerate(targets.items()):
        try:
            with open(path, encoding="utf-8") as f:
                lines = f.read().split("\n")
        except (OSError, UnicodeDecodeError) as e:
            problems.append(f"{plants[0][3]}: cannot read {plants[0][0]}: {e}")
            continue
        after = {}  # index of an original line -> Go text lines to insert after it
        for rel, anchor, text, where in plants:
            hits = [i for i, l in enumerate(lines) if anchor in l]
            if len(hits) != 1:
                problems.append(f"{where}: anchor {anchor!r} is in {len(hits)} "
                                f"lines of {rel}, want exactly 1")
                continue
            after.setdefault(hits[0], []).extend(text.split("\n"))
        if problems:
            continue
        out = []
        for i, l in enumerate(lines):
            out.append(l)
            if i in after:
                out.extend(after[i])
                out.append(f"//line {path}:{i + 2}")
        copy_dir = os.path.join(TMP, "plant", str(n))
        os.makedirs(copy_dir)
        copy = os.path.join(copy_dir, os.path.basename(path))
        with open(copy, "w", encoding="utf-8") as f:
            f.write("\n".join(out))
        copies[path] = copy
    if problems:
        for p in problems:
            say(f"plant: {p}")
        raise Refuse("plant refused: " + "; ".join(problems))
    if not copies:
        return None
    overlay = os.path.join(TMP, "overlay.json")
    with open(overlay, "w", encoding="utf-8") as f:
        json.dump({"Replace": copies}, f, indent=1)
    return overlay


def read_events(path):
    """Returns the events of a captured run; a plain text line becomes an Output."""
    with open(path, "rb") as f:
        text = f.read().decode("utf-8", "replace")
    events = []
    for line in text.split("\n"):
        ev = None
        if line.startswith("{"):
            try:
                ev = json.loads(line)
            except ValueError:
                pass
        if not (isinstance(ev, dict) and "Action" in ev):
            if line == "":
                continue
            ev = {"Output": line + "\n"}
        events.append(ev)
    return events


def output_lines(ev):
    out = ev.get("Output")
    return out.split("\n") if isinstance(out, str) else []


def decide(events, names, pattern, go_rc):
    """Returns (status, reason). go_rc is go's own exit status, or None when it is not known (a
    replay with no FORCED_GO_EXIT). Exclusions are read from every event of the run."""
    seen = {n: set() for n in names}
    build_failed = no_tests = False
    timed_out = None
    crashes, skips = [], []
    for ev in events:
        if ev.get("Action") == "build-fail":
            build_failed = True
        for l in output_lines(ev):
            m = STATUS_LINE.match(l)
            if m:
                if m.group(1) == "SKIP":
                    skips.append(m.group(2))
                for n in names:
                    if m.group(2).startswith(n + " "):
                        seen[n].add(m.group(1))
            if "[build failed]" in l or "[setup failed]" in l:
                build_failed = True
            if timed_out is None and (t := TIMEOUT_PANIC.match(l)):
                timed_out = t.group(0)
            if CRASH.match(l) and not TIMEOUT_PANIC.match(l):
                crashes.append(l)
            if "testing: warning: no tests to run" in l or "[no tests to run]" in l:
                no_tests = True
    saw = {}
    for n in names:
        s = seen[n]
        saw[n] = ("fail" if "FAIL" in s else "pass" if "PASS" in s
                  else "skip" if "SKIP" in s else "none")
    failed = [n for n in names if saw[n] == "fail"]

    if failed:
        for n in failed:
            say(f"output of {n}:")
            write_block("".join(ev["Output"] for ev in events
                                if isinstance(ev.get("Output"), str)
                                and isinstance(ev.get("Test"), str)
                                and (ev["Test"] == n or ev["Test"].startswith(n + "/"))))
    elif all(saw[n] == "none" for n in names):
        text = "".join(ev["Output"] for ev in events
                       if isinstance(ev.get("Output"), str) and not ev.get("Test"))
        if text:
            say("output outside the named tests:")
            write_block(text)
    for n in names:
        say(f"{n}: {saw[n]}")
    sys.stdout.flush()

    # The exclusions of the whole run: any of them leaves no named result to report.
    excluded = []
    if build_failed:
        excluded.append("the build failed")
    if timed_out:
        excluded.append(f"the test binary timed out ({timed_out})")
    if crashes:
        excluded.append(f"the run printed {crashes[0]!r}" + (f" and {len(crashes) - 1} more panic or fatal lines"
                                                             if len(crashes) > 1 else ""))
    if skips:
        excluded.append(f"the run skipped {skips[0]!r}" + (f" and {len(skips) - 1} more" if len(skips) > 1 else ""))
    if no_tests:
        excluded.append(f"no test matched -run {shlex.quote(pattern)}")
    if excluded:
        return 2, "; ".join(excluded)
    # An unknown native exit is refused before a failure or a pass can count.
    if go_rc is None:
        return 2, "go test's exit is not known, so no named result counts"
    if failed:
        if go_rc == 0:
            return 2, "failed: " + ", ".join(failed) + ", yet go test exited 0"
        return 1, "failed: " + ", ".join(failed)
    if all(saw[n] == "pass" for n in names):
        if go_rc == 0:
            return 0, "every named test passed"
        return 2, f"every named test passed, but go test's exit is {go_rc}, not 0"
    causes = [] if go_rc == 0 else [f"go test exited {go_rc}"]
    not_passed = ", ".join(f"{n} ({saw[n]})" for n in names if saw[n] != "pass")
    return 2, "; ".join(causes + [f"not passed: {not_passed}"])


def native_exit_from_env():
    value = os.environ.get("FORCED_GO_EXIT")
    if value is None:
        return None
    if not re.fullmatch(r"-?[0-9]{1,3}", value):
        raise Refuse(f"FORCED_GO_EXIT must be an exit status, not {value!r}")
    return int(value)


def main():
    race, timeout, plant_files, pkg, raw_names = parse(ARGS)
    names = []
    for n in raw_names:
        n = n.replace(" ", "_")
        if n not in names:
            names.append(n)
    pattern = run_pattern(names)
    pkg = pkg.removeprefix("./").rstrip("/")
    target = "./" if pkg in ("", ".") else f"./{pkg}/"
    overlay = plant(plant_files)

    cmd = ["go", "test", "-json", "-count=1", "-v", "-timeout", timeout, "-run", pattern]
    if race:
        cmd.append("-race")
    if overlay:
        cmd += ["-overlay", overlay]
    cmd.append(target)
    shown = ("CGO_ENABLED=1 " if race else "") + shlex.join(cmd)

    replay = os.environ.get("FORCED_GO_EVENTS")
    if replay is not None:
        if replay == "":
            raise Refuse("FORCED_GO_EVENTS is set but empty")
        print(f"forced-go: replay of {replay} in place of: {shown}", file=sys.stderr, flush=True)
        try:
            events = read_events(replay)
        except OSError as e:
            raise Refuse(f"cannot read FORCED_GO_EVENTS file: {e}")
        rc = native_exit_from_env()
        print(f"forced-go: native exit {'none' if rc is None else rc}", file=sys.stderr, flush=True)
        return decide(events, names, pattern, rc)

    go = shutil.which("go")
    if go is None:
        raise Refuse("no go on PATH")
    env = dict(os.environ)
    if race:
        env["CGO_ENABLED"] = "1"
    print(f"forced-go: {shown}", file=sys.stderr, flush=True)
    captured = os.path.join(TMP, "events")
    with open(captured, "wb") as f:
        rc = subprocess.run([go] + cmd[1:], stdin=subprocess.DEVNULL, stdout=f,
                            stderr=subprocess.STDOUT, env=env).returncode
    # Keep the native run: the whole stream, byte for byte, and go's own exit status.
    with open(captured, "rb") as f:
        stream = f.read()
    print(f"forced-go: native stream {len(stream)} bytes, sha256 {hashlib.sha256(stream).hexdigest()}:",
          file=sys.stderr, flush=True)
    sys.stderr.buffer.write(stream if stream.endswith(b"\n") or not stream else stream + b"\n")
    sys.stderr.buffer.flush()
    print(f"forced-go: native exit {rc}", file=sys.stderr, flush=True)
    return decide(read_events(captured), names, pattern, rc)


try:
    status, reason = main()
except Refuse as e:
    status, reason = 2, str(e)
except BaseException as e:  # a crash or an interrupt is never a test result
    status, reason = 2, f"internal error: {type(e).__name__}: {e}"
say(f"exit {status}: {reason}")
with open(os.path.join(TMP, "status"), "w") as f:
    f.write(str(status))
sys.exit(status)
PY
rc=$?
status=$(cat "$tmp/status" 2>/dev/null)
case $status in
0 | 1 | 2) exit "$status" ;;
esac
echo "forced-go: exit 2: internal error: python3 exited $rc with no status"
exit 2
