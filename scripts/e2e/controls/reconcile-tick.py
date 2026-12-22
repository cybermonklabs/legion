"""Apply one reconciliation regression to a scratch copy and print its unified diff."""

from argparse import ArgumentParser
from difflib import unified_diff
from os.path import lexists
from pathlib import Path
from sys import stdout


DAEMON = Path("packages/daemon/internal")


def replace_once(source: str, anchor: str, replacement: str) -> str:
    if source.count(anchor) != 1:
        raise ValueError(f"expected exactly one mutation site for {anchor!r}")
    return source.replace(anchor, replacement, 1)


def skip_child_start(source: str) -> str:
    # Skip only a child's first-phase promotion, before it can consume a slot.
    anchor = "\t\t\t\t}\n\t\t\t}\n\t\t\tnow := a.now()\n\t\t\tif takes {\n"
    return replace_once(
        source,
        anchor,
        "\t\t\t\t}\n\t\t\t}\n"
        "\t\t\tif kind == signals.PassTick && candidate.Kind == record.LineFirstPhase && !claim.IsTreeRoot(issue.Key, issue.Tree) {\n"
        "\t\t\t\tcontinue\n"
        "\t\t\t}\n"
        "\t\t\tnow := a.now()\n\t\t\tif takes {\n",
    )


def skip_child_close(source: str) -> str:
    # Still read and judge the checks; skip only the ready child's close on a tick.
    anchor = "\t\tif !waits {\n\t\t\treturn e.closeOnChecks(ctx, tx, issue, view, withdrawn)\n"
    return replace_once(
        source,
        anchor,
        "\t\tif !waits {\n"
        "\t\t\tapplied, _ := appliedFactOf(ctx)\n"
        "\t\t\tif _, tick := applied.fact.(intake.ReconcileTick); tick && !claim.IsTreeRoot(issue.Key, issue.Tree) {\n"
        "\t\t\t\treturn nil\n"
        "\t\t\t}\n"
        "\t\t\treturn e.closeOnChecks(ctx, tx, issue, view, withdrawn)\n",
    )


def skip_blocker_reread(source: str) -> str:
    # Leave child discovery and all tick handlers running; no blocker links supply read keys.
    source = replace_once(
        source,
        "\tissues, rows, facts, line, err := waitedOnJudgement(",
        "\tissues, _, facts, _, err := waitedOnJudgement(",
    )
    return replace_once(
        source,
        "\tfor _, blocked := range Blocked(rows, issues, line, facts) {\n"
        "\t\tfor _, blocker := range blocked.BlockedBy {\n"
        "\t\t\tadd(blocker)\n"
        "\t\t}\n"
        "\t}\n",
        "",
    )


CONTROLS = {
    "child-start": ("admit/admit.go", skip_child_start),
    "child-close": ("workflow/close_wait.go", skip_child_close),
    "blocker-reread": ("blockers/waited_on.go", skip_blocker_reread),
}


def main() -> None:
    parser = ArgumentParser(description=__doc__)
    parser.add_argument("origin", type=Path, help="original checkout (not modified)")
    parser.add_argument("scratch", type=Path, help="fresh copy outside any Git or Jujutsu checkout")
    parser.add_argument("control", choices=CONTROLS)
    args = parser.parse_args()
    origin, scratch = args.origin.resolve(strict=True), args.scratch.resolve(strict=True)
    if (
        scratch.is_relative_to(origin)
        or origin.is_relative_to(scratch)
        or any(lexists(parent / name) for parent in (scratch, *scratch.parents) for name in (".git", ".jj"))
    ):
        parser.error("the mutation requires a separate scratch copy without repository metadata")

    filename, mutate = CONTROLS[args.control]
    relative = DAEMON / filename
    target = scratch / relative
    if target.resolve(strict=True) != target or not target.is_file() or target.stat().st_nlink != 1:
        parser.error(f"the scratch target must be a regular file with no symlinks or shared hard links: {target}")
    before = target.read_text(encoding="utf-8")
    after = mutate(before)
    target.write_text(after, encoding="utf-8")
    stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), f"a/{relative}", f"b/{relative}"))


if __name__ == "__main__":
    main()
