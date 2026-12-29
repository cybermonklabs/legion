#!/usr/bin/env python3
"""The final tests, then the controls: each removes one rule and must turn its test red. Runs from the repository root in a build Job."""
import json, os, re, subprocess, sys, tempfile

ROOT = os.getcwd()
HERE = tempfile.mkdtemp(prefix="controls.")
DAEMON, PLUGIN = ROOT + "/packages/daemon", ROOT + "/packages/claude-envoy"
KEEPER = DAEMON + "/internal/launcher/claude.go"
BRIDGE = DAEMON + "/internal/claudebridge/bridge.go"
LAUNCH = DAEMON + "/internal/claudelaunch/claudelaunch.go"
HOOK = PLUGIN + "/hooks/session-hook.ts"
FIXTURE = ROOT + "/packages/contracts/fixtures/claude-pane/argv.json"

SAVES = ("./internal/launcher", "TestAClaudeSaveKeeps|TestAClaudeResumeRestoresNoList")
GO = [
    ("a failed list lets the transcript through", KEEPER,
     "\tif k.keep(ctx, k.sources, wholeFile) {\n\t\tk.keep(ctx, k.transcript, length)\n\t}\n",
     "\tk.keep(ctx, k.sources, wholeFile)\n\tk.keep(ctx, k.transcript, length)\n", *SAVES),
    ("the transcript is saved to its end", KEEPER,
     "k.keep(ctx, k.transcript, length)", "k.keep(ctx, k.transcript, max(length, wholeFile))", *SAVES),
    ("the pass that stops the list holds the transcript back", KEEPER,
     "nothing of it is overwritten\", f.path, err)\n\t\treturn true\n", "nothing of it is overwritten\", f.path, err)\n\t\treturn false\n", *SAVES),
    ("a stopped list holds the transcript back later", KEEPER,
     "\tif f.stopped || f.path == \"\" {\n\t\treturn true\n", "\tif f.stopped || f.path == \"\" {\n\t\treturn !f.stopped\n", *SAVES),
    ("another name of the list", KEEPER,
     "const SourcesSuffix = \".envoy-sources.ndjson\"", "const SourcesSuffix = \".envoy-sources.json\"", *SAVES),
    ("the restore reads the list first", KEEPER,
     "{k.transcript, k.sources, k.record}", "{k.sources, k.transcript, k.record}", *SAVES),
    ("the restore keeps another list", KEEPER,
     "\tcase !bytes.HasPrefix(local, row) && f.list:\n\t\treturn os.Remove(f.path)\n", "", *SAVES),
    ("the restore keeps a list over an empty row", KEEPER, " || f.list && len(row) == 0", "", *SAVES),
    ("a lost or spoilt list leaves the old row", KEEPER,
     "\tcase len(f.tail) == 0 && len(f.pending) == 0:\n\t\treturn nil\n", "\tdefault:\n\t\treturn nil\n", *SAVES),
    ("a list that was never saved gets an empty row", KEEPER,
     "\tcase len(f.tail) == 0 && len(f.pending) == 0:\n\t\treturn nil\n", "", *SAVES),
    ("a list cut at the end of a line changes the saved one", KEEPER,
     "whole && bytes.HasPrefix(f.tail, list)", "whole && bytes.Equal(f.tail, list)", *SAVES),
    ("lines that are no JSON are saved", KEEPER, "if !json.Valid(line) {", "if len(line) == 0 && !json.Valid(line) {", *SAVES),
    ("broken UTF-8 is saved", KEEPER, "if !utf8.Valid(content) || ", "if !utf8.Valid(nil) || ", *SAVES),
    ("a half line is saved", KEEPER, " || !bytes.HasSuffix(content, []byte(\"\\n\")) {", " {", *SAVES),
    ("a line whose save got no answer is forgotten", KEEPER,
     "whole := !lost && wholeLines(list)", "whole := (!lost || true) && wholeLines(list)", *SAVES),
    ("only the end of a long list is known", KEEPER, "\tif f.list {\n\t\treturn row\n", "\tif f.list && len(row) < tailWindow {\n\t\treturn row\n", *SAVES),
    ("no variable of the bridge", BRIDGE,
     ", SessionVariable+\"=\"+cfg.SessionID)", ")", "./internal/claudebridge", "TestTheBridgeTellsClaudeCodeWhichSessionItStarted"),
    ("an option that only a resume adds", LAUNCH,
     "\treturn append(argv, flag, args.Session,", "\tif args.Resume {\n\t\targv = append(argv, \"--carry-over\")\n\t}\n\treturn append(argv, flag, args.Session,",
     "./internal/claudelaunch", "TestArgvIsTheStartThatThePluginKnows"),
]
COMPARED = "process.env[\"LEGION_CLAUDE_BRIDGE_SESSION\"] === input.session_id"
TS = [
    ("the hook reads the launcher's variable", HOOK, COMPARED, "process.env[\"LEGION_CLAUDE_SESSION_ID\"] === input.session_id"),
    ("the hook asks only whether the variable is there", HOOK, COMPARED, "process.env[\"LEGION_CLAUDE_BRIDGE_SESSION\"] !== undefined"),
    ("an option that only a resume adds, in the fixture", FIXTURE, "    \"--resume\",\n", "    \"--carry-over\",\n    \"--resume\",\n"),
]
wrong = []


def run(command, cwd):
    done = subprocess.run(command, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    return done.returncode, done.stdout


def green(name, command, cwd, required=True):
    code, out = run(command, cwd)
    print(f"== {name}: exit {code}")
    lines = out.splitlines()
    print("\n".join("   " + l[:240] for l in (lines[-8:] if code == 0 else [l for l in lines if re.search(r"--- FAIL|\(fail\)|error|FAIL|_test\.go:|not permitted", l)][:60])), flush=True)
    if code and required:
        wrong.append(name)


def control(name, code, out):
    failed = [l.strip() for l in out.splitlines() if "--- FAIL" in l or "(fail)" in l]
    red = code != 0 and bool(failed)
    print(f"== control, {name}: {'red' if red else 'NOT RED'} (exit {code})")
    print("\n".join("   " + l[:200] for l in (failed[:12] or out.splitlines()[-12:])), flush=True)
    if not red:
        wrong.append(name)


def mutated(path, old, new):
    text = open(path).read()
    assert text.count(old) == 1, (path, old, text.count(old))
    return text, text.replace(old, new)


for _, path, old, new, *_ in GO + TS:
    mutated(path, old, new)
assert os.environ.get("LEGION_TEST_PG_DSN"), "no PostgreSQL for the tests"

green("internal/launcher, the Claude tests", ["go", "test", "./internal/launcher", "-run", "Claude", "-count=1"], DAEMON)
green("internal/launcher, whole", ["go", "test", "./internal/launcher", "-count=1"], DAEMON, required=False)
green("internal/claudelaunch and claudebridge", ["go", "test", "./internal/claudelaunch", "./internal/claudebridge", "-count=1"], DAEMON)
for at, (name, path, old, new, package, tests) in enumerate(GO):
    copy, overlay = f"{HERE}/{at}.go", f"{HERE}/{at}.json"
    open(copy, "w").write(mutated(path, old, new)[1])
    json.dump({"Replace": {path: copy}}, open(overlay, "w"))
    control(name, *run(["go", "test", "-overlay", overlay, package, "-run", tests, "-count=1"], DAEMON))

green("bun install", ["bun", "install", "--frozen-lockfile"], ROOT)
BUN_TEST = ["bun", "test", "--timeout=60000", "--preload", "@legion/test-fixtures/row-deadline", "tests/claude-launch.test.ts", "tests/transcript-sources.test.ts"]
green("both plugin test files", BUN_TEST, PLUGIN)
green("typecheck of claude-envoy", ["bun", "run", "typecheck"], PLUGIN)
green("typecheck of contracts", ["bun", "run", "typecheck"], ROOT + "/packages/contracts")
for name, path, old, new in TS:
    text, changed = mutated(path, old, new)
    try:
        open(path, "w").write(changed)
        control(name, *run([*BUN_TEST, "-t", "Legion"], PLUGIN))
    finally:
        open(path, "w").write(text)

print("WRONG: " + "; ".join(wrong) if wrong else "ALL AS WANTED")
sys.exit(bool(wrong))
