#!/usr/bin/env python3
"""c-pointers of INFRA-6331's Verification: no text points at a skill, reference or section the
rebuild deleted.

Usage: python3 -I c-pointers.py <legion clone> <HEAD> <deployment clone> <deployment commit> <out dir>
       [--judged c-pointers-judged.tsv] [--plant]

Deleted targets: every Markdown or reference file, skill and section under the rebuilt scopes
(skills/, packages/daemon/internal/prompts/, packages/pi-legion/agents/, packages/claude-envoy/skills/,
.legion/) at any of the BASES (main before and during the rebuild, the nine bases of the December
runs) that HEAD no longer has:
- a file whose path HEAD lacks;
- a skill whose directory no skill location at HEAD has;
- a section (a Markdown heading, or the bold title of a numbered or bulleted step) whose text no
  scope file at HEAD holds as a section. A section whose text HEAD still holds somewhere is searched
  by its anchor in its own file only.

Corpus at HEAD: the deployment repository's Legion instructions (legion/instructions/, legion/references/
at the deployment commit), the remaining skills (skills/), the role prompts
(packages/daemon/internal/prompts/roles/, .legion/roles/) and the task agents (packages/pi-legion/agents/).

Needles: a file's path and each path suffix of two or more parts that no live file ends with, and its
base name when no live file has it; skill://<skill>, skills/<skill>/, `<skill>` and "<skill> skill";
a section's name in typographic or straight double quotes, and its anchor.

Each hit is printed with its line. A hit listed in --judged (text, needle, line, reason) is judged; the
verdict is PASS only when every hit is judged as no pointer to a deleted target. --plant adds the
negative control: a copy of legion/instructions/staging.md with one planted reference to a deleted
section, which must be reported as an unjudged hit. Exit 0 when the verdict is PASS (and, with --plant,
the planted line is found); 1 otherwise.
"""

import json
import re
import subprocess
import sys
from pathlib import Path

BASES = [
    "87c8a10f7c6690828c24f272e49a1d90ba2ea5f4", "506b47a5ccdfeaec65ae4e5ad1c5a36ebd9db880",
    "398b70c60159342a5175dc81bf6a27d3dfde8aac", "60e5c787625307d635f37ba9fe9c0f478f0f737e",
    "4a043cf773f692b97ee2beb4e35a2c8246a5b3f5", "63e94687c815b79cc786307d41a9e261e049768d",
    "fa18db0911a5b7fe10cacd4da171d102683ea60b", "b5417d4ca8646784fae15cbe4ac459fcb973359d",
    "8c292bf77312e0469fc61758d9e86ad91d5dcbf6",
]
SCOPES = ["skills/", "packages/daemon/internal/prompts/", "packages/pi-legion/agents/", "packages/claude-envoy/skills/", ".legion/"]
LEGION_CORPUS = ["skills/", "packages/daemon/internal/prompts/roles/", ".legion/roles/", "packages/pi-legion/agents/"]
DEPLOY_CORPUS = ["legion/instructions/", "legion/references/"]
TEXT = re.compile(r"\.(md|txt|py|sh|ts|json|ya?ml)$")
PLANT_FILE = "legion/instructions/staging.md"


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True).stdout


def tree(repo, rev, prefixes):
    """path -> (mode, blob) under the prefixes at rev."""
    out = {}
    for line in git(repo, "ls-tree", "-r", "-z", rev, "--", *prefixes).decode().split("\0"):
        if not line:
            continue
        meta, path = line.split("\t", 1)
        mode, kind, oid = meta.split()
        if kind == "blob":
            out[path] = (mode, oid)
    return out


def blobs(repo, oids):
    """oid -> text, read with one git cat-file --batch."""
    oids = sorted(set(oids))
    if not oids:
        return {}
    proc = subprocess.run(["git", "-C", str(repo), "cat-file", "--batch"], input="\n".join(oids).encode() + b"\n",
                          check=True, capture_output=True)
    data, out, at = proc.stdout, {}, 0
    for oid in oids:
        nl = data.index(b"\n", at)
        header = data[at:nl].decode().split()
        size = int(header[2])
        out[oid] = data[nl + 1:nl + 1 + size].decode("utf-8", "replace")
        at = nl + 1 + size + 1
    return out


FENCE = re.compile(r"^\s*(```|~~~)")
HEADING = re.compile(r"^(#{1,6})\s+(.+?)\s*#*\s*$")
BOLD_STEP = re.compile(r"^\s*(?:[-*+]|\d+[.)])\s+\*\*([^*]+?)\*\*")


def clean(title):
    title = re.sub(r"[`*_]", "", title).strip()
    title = re.sub(r"^\d+[.)]\s+", "", title)
    return title.rstrip(".:").strip()


def slug(title):
    s = title.lower()
    s = re.sub(r"[^\w\- ]", "", s)
    return s.replace(" ", "-")


def sections(text):
    """Section names of a Markdown text: headings and bold step titles outside code fences."""
    out, fenced = [], False
    for line in text.splitlines():
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        m = HEADING.match(line)
        if m:
            out.append(("heading", clean(m.group(2))))
            continue
        m = BOLD_STEP.match(line)
        if m:
            out.append(("step", clean(m.group(1))))
    return [(k, t) for k, t in out if len(t) >= 3]


def skill_of(path):
    m = re.match(r"(?:packages/[^/]+/)?skills/([^/]+)/", path)
    return m.group(1) if m else None


def main():
    args = sys.argv[1:]
    judged_path = None
    plant = "--plant" in args
    if plant:
        args.remove("--plant")
    if "--judged" in args:
        i = args.index("--judged")
        judged_path = args[i + 1]
        del args[i:i + 2]
    repo, head, deploy, deploy_rev, out = Path(args[0]), args[1], Path(args[2]), args[3], Path(args[4])
    out.mkdir(parents=True, exist_ok=True)
    log = []

    def say(line):
        print(line)
        log.append(line)

    head = git(repo, "rev-parse", head).decode().strip()
    deploy_rev = git(deploy, "rev-parse", deploy_rev).decode().strip()
    say(f"head {head}; deployment {deploy_rev}; bases {' '.join(BASES)}")

    head_scope = tree(repo, head, SCOPES)
    head_all = set(git(repo, "ls-tree", "-r", "--name-only", "-z", head).decode().split("\0")) - {""}
    deploy_all = set(git(deploy, "ls-tree", "-r", "--name-only", "-z", deploy_rev).decode().split("\0")) - {""}
    live_paths = head_all | deploy_all
    head_texts = blobs(repo, [o for p, (m, o) in head_scope.items() if p.endswith(".md") and m != "120000"])
    live_sections, live_sections_of = set(), {}
    for p, (m, o) in head_scope.items():
        if o in head_texts:
            names = {t for _, t in sections(head_texts[o])}
            live_sections_of[p] = names
            live_sections |= names
    live_skills = {skill_of(p) for p in head_all if skill_of(p)}

    # Inventory of deleted targets.
    deleted_files, deleted_skills, deleted_sections = {}, {}, {}
    for base in BASES:
        base_scope = tree(repo, base, SCOPES)
        texts = blobs(repo, [o for p, (m, o) in base_scope.items() if p.endswith(".md") and m != "120000"])
        for path, (mode, oid) in base_scope.items():
            if mode == "120000" or not TEXT.search(path):
                continue
            if path not in head_all:
                deleted_files.setdefault(path, base)
            s = skill_of(path)
            if s and s not in live_skills:
                deleted_skills.setdefault(s, base)
            if oid in texts:
                for kind, title in sections(texts[oid]):
                    if title in live_sections_of.get(path, set()):
                        continue
                    key = (path, title)
                    if key not in deleted_sections:
                        # Searched by name only when no scope file at HEAD holds the name as a section;
                        # otherwise by its anchor in its own file.
                        deleted_sections[key] = {"kind": kind, "base": base, "by_quote": title not in live_sections}
    say(f"deleted files: {len(deleted_files)}; deleted skills: {len(deleted_skills)} ({' '.join(sorted(deleted_skills))}); "
        f"deleted sections: {len(deleted_sections)} ({sum(1 for v in deleted_sections.values() if v['by_quote'])} searched by name, "
        f"the rest by anchor only)")

    # Needles.
    needles = {}

    def add(needle, target):
        if len(needle) >= 4:
            needles.setdefault(needle, set()).add(target)

    live_basenames = {p.rsplit("/", 1)[-1] for p in live_paths}
    for path in deleted_files:
        target = f"file {path}"
        add(path, target)
        parts = path.split("/")
        for i in range(1, len(parts) - 1):
            suffix = "/".join(parts[i:])
            if not any(lp == suffix or lp.endswith("/" + suffix) for lp in live_paths):
                add(suffix, target)
        base = parts[-1]
        if base not in live_basenames and base not in ("SKILL.md", "README.md", "AGENTS.md"):
            add(base, target)
    for s in deleted_skills:
        target = f"skill {s}"
        for n in (f"skill://{s}", f"skills/{s}/", f"`{s}`", f"{s} skill"):
            add(n, target)
    for (path, title), info in deleted_sections.items():
        target = f"section {path} :: {title}"
        anchor = "#" + slug(title)
        add(path.rsplit("/", 1)[-1] + anchor, target)
        if info["by_quote"]:
            add(f"\u201c{title}\u201d", target)
            add(f"\"{title}\"", target)
    say(f"needles: {len(needles)}")

    # Corpus.
    corpus = {}
    legion_tree = tree(repo, head, LEGION_CORPUS)
    lt = blobs(repo, [o for p, (m, o) in legion_tree.items() if m != "120000" and TEXT.search(p)])
    for p, (m, o) in legion_tree.items():
        if o in lt:
            corpus[f"legion:{p}"] = lt[o]
    deploy_tree = tree(deploy, deploy_rev, DEPLOY_CORPUS)
    dt = blobs(deploy, [o for p, (m, o) in deploy_tree.items() if m != "120000" and TEXT.search(p)])
    for p, (m, o) in deploy_tree.items():
        if o in dt:
            corpus[f"deploy:{p}"] = dt[o]
    planted_line = None
    if plant:
        # A reference to one deleted section, planted in a copy of one deployment instruction file.
        by_quote = sorted(k for k, v in deleted_sections.items() if v["by_quote"] and v["kind"] == "heading")
        choice = next((k for k in by_quote if "roles/core/tester.md" in k[0]), by_quote[0])
        rel = choice[0].split("internal/prompts/", 1)[-1]
        planted_line = f"When a round returns, follow \u201c{choice[1]}\u201d in {rel}#{slug(choice[1])}."
        original = corpus.get(f"deploy:{PLANT_FILE}", "")
        corpus[f"deploy:{PLANT_FILE}"] = original + "\n" + planted_line + "\n"
        say(f"control: planted in a copy of {PLANT_FILE}: {planted_line}")
    say(f"corpus: {len(corpus)} texts ({sum(1 for k in corpus if k.startswith('deploy:'))} deployment, "
        f"{sum(1 for k in corpus if k.startswith('legion:'))} Legion)")

    # Search. A needle that starts or ends with a name character must not continue a longer name there
    # (skill://dispatch is not skill://dispatch-writing-specs). A backticked skill name (`dispatch`,
    # `legion-worker`) names a command, cluster or image as often as a skill, so it counts only on a line
    # that says "skill"; the canonical pointer skill://<name> is searched without that condition.
    name_char = re.compile(r"[\w-]")
    backticked_skill = {f"`{s}`" for s in deleted_skills}
    hits = []
    for name, text in sorted(corpus.items()):
        lines = text.splitlines()
        for needle, targets in needles.items():
            start = 0
            while True:
                at = text.find(needle, start)
                if at < 0:
                    break
                start = at + len(needle)
                end = at + len(needle)
                if name_char.match(needle[-1]) and end < len(text) and name_char.match(text[end]):
                    continue
                if name_char.match(needle[0]) and at > 0 and name_char.match(text[at - 1]):
                    continue
                lineno = text.count("\n", 0, at) + 1
                content = lines[lineno - 1].strip() if lineno - 1 < len(lines) else ""
                if needle in backticked_skill and "skill" not in content.lower():
                    continue
                hits.append({"text": name, "line": lineno, "needle": needle, "targets": sorted(targets), "content": content})

    judged = {}
    if judged_path:
        for row in Path(judged_path).read_text().splitlines():
            if not row.strip() or row.startswith("#"):
                continue
            text, needle, content, reason = row.split("\t", 3)
            judged[(text, needle, content)] = reason
    unjudged = []
    for h in hits:
        reason = judged.get((h["text"], h["needle"], h["content"]))
        h["judged"] = reason
        if reason is None:
            unjudged.append(h)
        say(f"{'JUDGED' if reason else 'HIT'} {h['text']}:{h['line']} needle={h['needle']!r} -> {'; '.join(h['targets'])}")
        say(f"    | {h['content'][:300]}")
        if reason:
            say(f"    = {reason}")
    say(f"hits: {len(hits)}; judged: {len(hits) - len(unjudged)}; unjudged: {len(unjudged)}")

    report = {"head": head, "deployment": deploy_rev, "bases": BASES,
              "deleted_files": sorted(deleted_files), "deleted_skills": sorted(deleted_skills),
              "deleted_sections": [{"file": p, "name": t, **v} for (p, t), v in sorted(deleted_sections.items())],
              "needles": len(needles), "corpus": sorted(corpus), "hits": hits, "planted": planted_line}
    suffix = "-control" if plant else ""
    (out / f"c-pointers{suffix}.json").write_text(json.dumps(report, indent=1))
    (out / f"c-pointers{suffix}.log").write_text("\n".join(log) + "\n")
    if plant:
        found = [h for h in unjudged if h["text"] == f"deploy:{PLANT_FILE}" and h["content"] == planted_line]
        say(f"control: the planted reference is {'found' if found else 'NOT FOUND'} ({len(found)} unjudged hits on the planted line)")
        sys.exit(0 if found else 1)
    verdict = not unjudged
    say(f"c-pointers: {'PASS' if verdict else 'UNJUDGED HITS: read each and judge it'}")
    sys.exit(0 if verdict else 1)


if __name__ == "__main__":
    main()
