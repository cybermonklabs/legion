"""The mutations of strategy.sh's controls that run from a scratch copy.

usage: python3 mutate.py <copy> <control>

  no-ce-strategy           takes ce-strategy out of the architect's skill row
                           (packages/pi-shared/src/role-skills.json), which the panes' plugins bundle
  head-agents-principles   puts a Design principles section back into the root AGENTS.md
  head-no-root-principles  takes the Principles section out of the root ARCHITECTURE.md
  head-package-missing     removes the ARCHITECTURE.md of the first package under packages/
  head-codeowners          takes every CODEOWNERS line that names ARCHITECTURE.md out

Each prints what it changed and exits 1 where its file holds nothing to change, so a control whose
mutation no longer applies fails rather than run the head unchanged.
"""
import json
import pathlib
import re
import sys


def no_ce_strategy(copy):
    path = copy / "packages/pi-shared/src/role-skills.json"
    rows = json.loads(path.read_text())
    row = rows["architect"]
    changed = False
    for package, skills in (row.items() if isinstance(row, dict) else []):
        if isinstance(skills, list) and "ce-strategy" in skills:
            skills.remove("ce-strategy")
            changed = True
    if not changed:
        sys.exit(f"mutate.py: {path}'s architect row offers no ce-strategy")
    path.write_text(json.dumps(rows, indent=2) + "\n")
    print(f"- {path}: ce-strategy out of the architect's row")


def agents_principles(copy):
    path = copy / "AGENTS.md"
    path.write_text(path.read_text() + "\n## Design principles\n\n- Events over polling.\n")
    print(f"+ {path}: a Design principles section")


def no_root_principles(copy):
    path = copy / "ARCHITECTURE.md"
    before = path.read_text()
    after = re.sub(r"(?ims)^#+[^\n]*principles[^\n]*\n.*?(?=^#+ |\Z)", "", before)
    if after == before:
        sys.exit(f"mutate.py: {path} holds no Principles section")
    path.write_text(after)
    print(f"- {path}: its Principles section")


def package_missing(copy):
    for package in sorted((copy / "packages").iterdir()):
        if (package / "ARCHITECTURE.md").is_file():
            (package / "ARCHITECTURE.md").unlink()
            print(f"- {package}/ARCHITECTURE.md")
            return
    sys.exit("mutate.py: no package holds an ARCHITECTURE.md")


def codeowners(copy):
    path = copy / ".github/CODEOWNERS"
    lines = path.read_text().splitlines(keepends=True)
    kept = [line for line in lines if "ARCHITECTURE.md" not in line]
    if len(kept) == len(lines):
        sys.exit(f"mutate.py: {path} names no ARCHITECTURE.md")
    path.write_text("".join(kept))
    print(f"- {path}: {len(lines) - len(kept)} lines naming ARCHITECTURE.md")


MUTATIONS = {"no-ce-strategy": no_ce_strategy, "head-agents-principles": agents_principles, "head-no-root-principles": no_root_principles,
             "head-package-missing": package_missing, "head-codeowners": codeowners}


def main():
    copy, arm = pathlib.Path(sys.argv[1]), sys.argv[2]
    if arm not in MUTATIONS:
        sys.exit(f"mutate.py: no mutation is named {arm}")
    MUTATIONS[arm](copy)


if __name__ == "__main__":
    main()
