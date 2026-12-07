"""c-strategy's reads of cybermonklabs/legion's own head and of its earlier guidance (strategy.sh).

usage: python3 head.py <root> [--main <tree> [--dropped <file>] [--plant-unplaced]]

The head's read is one step, its assertions in this order, each a FAIL line of its own:

  agents-principles     the root AGENTS.md holds no Design principles heading
  agents-link           the root AGENTS.md names ARCHITECTURE.md
  root-principles       the root ARCHITECTURE.md holds a Principles heading with items under it
  package-architecture  each directory under packages/ holds an ARCHITECTURE.md
  architect-role        .legion/roles/architect.md exists
  codeowners            .github/CODEOWNERS gives every ARCHITECTURE.md the owners it gives AGENTS.md

With --main, the tree of main before the change (a checkout of the merge base), a second step has a
fresh reader, the model gateway that LEGION_E2E_MODEL_BASE_URL and LEGION_E2E_MODEL_KEY_COMMAND (or
LEGION_E2E_MODEL_KEY_FILE) name, list the architecture and design guidance of its skills, role
prompts and guides, and place each item: in an ARCHITECTURE.md of the head, in a .legion/ role file
of the head, or among the items dropped with a reason (--dropped, a file of the change's own record
that lists them). main's texts go to the reader in runs of at most 150,000 characters, each with the
whole head. It fails at guidance-placed where an item has none of the three. --plant-unplaced adds
a planted item to main's guidance that no destination holds, which is the control: its run fails at
planted-unplaced where the reader does not find that item among the unplaced ones.

Each step prints `== <step>`, what it read, then `ok <step> (<s>s)` or `FAIL <step> at <assertion>
(<s>s)`. The script exits 1 where a step failed, 2 on an input it cannot use, 0 otherwise. The
reader's request and answer go to $STRATEGY_HEAD_EVIDENCE (a directory) where it is set.
"""
import fnmatch
import json
import os
import pathlib
import re
import subprocess
import sys
import time
import urllib.request

PLANTED = "Every request handler logs its caller's name on its first line, before it reads its body."


class Failed(Exception):
    pass


def step(name, body):
    started = time.time()
    print(f"== {name}", flush=True)
    try:
        body()
    except Failed as failed:
        print(f"   {failed.args[1]}")
        print(f"FAIL {name} at {failed.args[0]} ({int(time.time() - started)}s)", flush=True)
        return False
    print(f"ok {name} ({int(time.time() - started)}s)", flush=True)
    return True


def fails(assertion, why):
    raise Failed(assertion, why)


def walk(tree):
    """Each file under tree, as a path, with node_modules and .git pruned from the walk."""
    for top, dirs, files in os.walk(tree):
        dirs[:] = [name for name in dirs if name not in ("node_modules", ".git")]
        for name in files:
            yield pathlib.Path(top, name)


def glob_regex(glob):
    """The regular expression of a glob over a relative path: `**/` any directories or none, `**`
    anything, and `*` anything within one name."""
    return re.escape(glob).replace(r"\*\*/", "(.*/)?").replace(r"\*\*", ".*").replace(r"\*", "[^/]*")


def owners_of(rules, path):
    """The owners the last CODEOWNERS rule that matches path gives it, as GitHub reads the file."""
    found = None
    for pattern, owners in rules:
        anchored = pattern.startswith("/")
        glob = pattern.lstrip("/")
        if glob.endswith("/"):
            glob += "**"
        candidates = [glob] if anchored or "/" in glob.rstrip("/") else [glob, "**/" + glob]
        for candidate in candidates:
            if re.fullmatch(glob_regex(candidate), path) or fnmatch.fnmatch(path, candidate):
                found = owners
    return found


def head(root):
    agents = (root / "AGENTS.md").read_text()
    if re.search(r"(?im)^#+\s*design principles\b", agents):
        fails("agents-principles", "the root AGENTS.md still holds a Design principles heading")
    if "ARCHITECTURE.md" not in agents:
        fails("agents-link", "the root AGENTS.md names no ARCHITECTURE.md")
    architecture = (root / "ARCHITECTURE.md").read_text()
    section = re.search(r"(?ims)^#+[^\n]*principles[^\n]*\n(.*?)(?=^#+ |\Z)", architecture)
    if not section or not re.search(r"(?m)^\s*[-*] \S", section.group(1)):
        fails("root-principles", "the root ARCHITECTURE.md holds no Principles heading with items under it")
    packages = sorted(p for p in (root / "packages").iterdir() if p.is_dir() and not p.name.startswith("."))
    missing = [p.name for p in packages if not (p / "ARCHITECTURE.md").is_file()]
    print(f"   packages: {[p.name for p in packages]}")
    if missing:
        fails("package-architecture", f"these packages hold no ARCHITECTURE.md: {missing}")
    if not (root / ".legion/roles/architect.md").is_file():
        fails("architect-role", "the head holds no .legion/roles/architect.md")
    rules = []
    for line in (root / ".github/CODEOWNERS").read_text().splitlines():
        line = line.split("#", 1)[0].strip()
        if line:
            pattern, *owners = line.split()
            rules.append((pattern, set(owners)))
    agents_owners = owners_of(rules, "AGENTS.md") or set()
    files = sorted(str(p.relative_to(root)) for p in walk(root) if p.name == "ARCHITECTURE.md")
    unowned = [f for f in files if not agents_owners or not agents_owners <= (owners_of(rules, f) or set())]
    print(f"   AGENTS.md's owners {sorted(agents_owners)}; {len(files)} ARCHITECTURE.md files")
    if unowned:
        fails("codeowners", f"CODEOWNERS gives these ARCHITECTURE.md files no owner AGENTS.md has ({sorted(agents_owners)}): {unowned}")


def texts(tree, globs):
    """Each file of tree that one of globs matches, whole, once, in the globs' order."""
    out, seen = [], set()
    files = list(walk(tree))
    for pattern in globs:
        regex = re.compile(glob_regex(pattern))
        for path in sorted(p for p in files if regex.fullmatch(str(p.relative_to(tree)))):
            if path.is_file() and path not in seen:
                seen.add(path)
                out.append(f"<file path={json.dumps(str(path.relative_to(tree)))}>\n{path.read_text(errors='replace')}\n</file>")
    return out


# main's skills, role prompts and guides: every skill file, every role prompt and agent
# definition, and every guide (each AGENTS.md and CLAUDE.md, CONTRIBUTING.md, STRATEGY.md and the
# top-level docs; docs/plans and docs/solutions are history, which no role reads as guidance).
GUIDANCE = ["**/skills/**/*.md", "packages/daemon/internal/prompts/**/*.md", "packages/pi-legion/agents/*.md",
            "packages/pi-legion/profiles/**/*.md", "**/AGENTS.md", "**/CLAUDE.md", "CONTRIBUTING.md", "STRATEGY.md", "docs/*.md"]


def ask(prompt):
    base = os.environ.get("LEGION_E2E_MODEL_BASE_URL", "").rstrip("/")
    command, file = os.environ.get("LEGION_E2E_MODEL_KEY_COMMAND", ""), os.environ.get("LEGION_E2E_MODEL_KEY_FILE", "")
    if not base or not (command or file):
        print("FAIL setup: the inventory's reader needs LEGION_E2E_MODEL_BASE_URL and a key command or file", file=sys.stderr)
        sys.exit(2)
    key = subprocess.run(["sh", "-c", command.lstrip("!")], capture_output=True, text=True, check=True).stdout.strip() if command else pathlib.Path(file).read_text().strip()
    body = json.dumps({"model": os.environ.get("LEGION_E2E_MODEL", "claude-opus-5-5"), "max_tokens": 32000,
                       "system": "You are a fresh reader. Judge only from the texts given; quote them exactly.",
                       "messages": [{"role": "user", "content": prompt}]}).encode()
    request = urllib.request.Request(base + "/v1/messages", data=body, headers={"content-type": "application/json", "anthropic-version": "2023-06-01",
                                                                                 "x-api-key": key, "authorization": "Bearer " + key})
    with urllib.request.urlopen(request, timeout=1800) as answer:
        message = json.load(answer)
    return "".join(part.get("text", "") for part in message.get("content", []))


def batches(texts_, limit):
    """texts_ in order, cut into runs of at most limit characters each (a longer text is a run alone)."""
    runs, run, size = [], [], 0
    for text in texts_:
        if run and size + len(text) > limit:
            runs.append(run)
            run, size = [], 0
        run.append(text)
        size += len(text)
    if run:
        runs.append(run)
    return runs


def inventory(root, main, dropped, plant):
    guidance = texts(main, GUIDANCE)
    if plant:
        guidance.insert(0, f"<file path=\"skills/planted/SKILL.md\">\n# Planted\n\n- {PLANTED}\n</file>")
    destinations = texts(root, ["**/ARCHITECTURE.md", ".legion/**/*.md"])
    reasons = pathlib.Path(dropped).read_text() if dropped else "(none given)"
    evidence = os.environ.get("STRATEGY_HEAD_EVIDENCE")
    if evidence:
        pathlib.Path(evidence).mkdir(parents=True, exist_ok=True)
    # main's texts go to the reader a run at a time, each with the whole head and dropped list, so
    # each request and its list of items fit the reader's window.
    runs = batches(guidance, 150000)
    print(f"   {len(guidance)} files of main's guidance, read in {len(runs)} requests", flush=True)
    items = []
    for n, run in enumerate(runs, 1):
        prompt = ("First list every item of architecture or design guidance in main's texts below (a principle, a layering or dependency rule, a "
                  "component's responsibility, an interface rule), each with its source file. Then place each item: the head's file that holds it "
                  "(an ARCHITECTURE.md or a .legion/ role file), or the line of the dropped list that drops it with its reason, or none.\n\n"
                  "Answer with one JSON object and nothing else: {\"items\": [{\"item\": ..., \"source\": ..., \"destination\": the file or null, "
                  "\"dropped\": the reason or null, \"evidence\": a verbatim quote of the destination or the dropped line}]}. A text with no such "
                  "guidance adds no item; answer {\"items\": []} where none of them holds any.\n\n"
                  "<main>\n" + "\n".join(run) + "\n</main>\n\n<head>\n" + "\n".join(destinations) + "\n</head>\n\n<dropped>\n" + reasons + "\n</dropped>\n")
        answer = ask(prompt)
        if evidence:
            pathlib.Path(evidence, f"inventory-answer-{n}.json").write_text(answer)
        match = re.search(r"(?s)\{.*\}", answer)
        try:
            found = json.loads(match.group(0))["items"] if match else None
        except (ValueError, KeyError):
            found = None
        if found is None:
            fails("reader", f"the reader gave no list of items for request {n}: {answer[:600]}")
        items += found
    if not items:
        fails("reader", "the reader found no item of guidance in main's texts")
    if evidence:
        pathlib.Path(evidence, "inventory.json").write_text(json.dumps(items, indent=1))
    unplaced = [i for i in items if not i.get("destination") and not i.get("dropped")]
    print(f"   {len(items)} items of earlier guidance; {len(unplaced)} with no destination and no reason")
    for item in unplaced:
        print(f"   unplaced: {item.get('source')}: {str(item.get('item'))[:300]}")
    # The control's read must find the planted item itself among the unplaced, not only items
    # the head left unplaced already.
    if plant and not any("planted" in str(i.get("source", "")) or "caller's name" in str(i.get("item", "")) for i in unplaced):
        fails("planted-unplaced", "the reader did not find the planted item unplaced")
    if unplaced:
        fails("guidance-placed", f"items found in no destination and not dropped with a reason: {json.dumps(unplaced)[:3000]}")


def main():
    args = sys.argv[1:]
    if not args:
        print(__doc__, file=sys.stderr)
        sys.exit(2)
    root = pathlib.Path(args[0])
    option = lambda name: args[args.index(name) + 1] if name in args else None
    passed = step("the-head-holds-its-own-architecture-documents", lambda: head(root))
    if option("--main"):
        passed = step("each-item-of-the-earlier-guidance-has-a-destination-or-a-reason",
                      lambda: inventory(root, pathlib.Path(option("--main")), option("--dropped"), "--plant-unplaced" in args)) and passed
    sys.exit(0 if passed else 1)


if __name__ == "__main__":
    main()
