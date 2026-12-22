"""The mutations of mode-switch.sh's two controls, applied to a scratch copy.

usage: python3 mutate.py <copy> no-owning-notice|no-owning-mode

no-owning-notice takes the owning-the-work message out of the daemon's workflow: the line of
designApproved that adds it to the design-approved notice's reason
(packages/daemon/internal/workflow/gate.go), and the line of resumeTaskFor that adds it to the resume
task (packages/daemon/internal/workflow/awaiting_reconcile.go).

no-owning-mode takes the owning-the-work mode out of the architect's role texts
(packages/daemon/internal/prompts/roles/): from architect.md the switch and its two mode
definitions; from architect-child.md the sentence that names the parent's approval as the switch.

Each prints its diff and exits 1 where a file holds nothing it takes out, so a control whose mutation
no longer applies fails rather than run the head unchanged.
"""
import difflib
import pathlib
import re
import sys

WORKFLOW = "packages/daemon/internal/workflow"
ROLES = "packages/daemon/internal/prompts/roles"


def drop_lines(text, pattern):
    lines = text.splitlines(keepends=True)
    kept = [line for line in lines if not re.search(pattern, line)]
    return "".join(kept) if len(kept) < len(lines) else None


def drop_modes(text):
    return remove_once(
        text,
        r"(?m)^Your root or child part tells you when to switch modes\.\n\n"
        r"- \*\*Spec-writing\.\*\* [^\n]+\n"
        r"- \*\*Owning the work\.\*\* [^\n]+\n\n",
    )


def remove_once(text, pattern):
    result, removed = re.subn(pattern, "", text)
    return result if removed == 1 else None


def drop_sentences(text):
    return remove_once(text, r"(?m)^The parent architect's approving review switches you from spec-writing to owning the work\. ")


MUTATIONS = {
    "no-owning-notice": [
        (f"{WORKFLOW}/gate.go", lambda t: drop_lines(t, r"^\s*notice\.Reason = strings\.TrimSpace\(notice\.Reason \+ \" \" \+ ownsTheWork\)")),
        (f"{WORKFLOW}/awaiting_reconcile.go", lambda t: drop_lines(t, r"^\s*task \+= \" \" \+ ownsTheWork")),
    ],
    "no-owning-mode": [
        (f"{ROLES}/architect.md", drop_modes),
        (f"{ROLES}/architect-child.md", drop_sentences),
    ],
}


def main():
    copy, arm = pathlib.Path(sys.argv[1]), sys.argv[2]
    if arm not in MUTATIONS:
        sys.exit(f"mutate.py: no mutation is named {arm}")
    for name, mutate in MUTATIONS[arm]:
        path = copy / name
        before = path.read_text()
        after = mutate(before)
        if after is None:
            sys.exit(f"mutate.py: {path} holds nothing the {arm} mutation takes out")
        path.write_text(after)
        sys.stdout.writelines(difflib.unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True), f"a/{name}", f"b/{name}"))


if __name__ == "__main__":
    main()
