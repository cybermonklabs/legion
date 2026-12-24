"""Apply one cutover control to a scratch copy and print its unified diff."""

from argparse import ArgumentParser
from difflib import unified_diff
from pathlib import Path
from subprocess import check_output
from sys import stdout


BASE = "70497cda6f514e08e7e266ddbd2db93ccf736613"
ADMIT = "packages/daemon/internal/admit/admit.go"
OWED = "packages/daemon/internal/admit/owed_pass.go"
DAEMON = "packages/daemon/internal/daemon/"
OUTBOX = DAEMON + "outbox.go"
TICK_REASON = "Cutover restored interval tick."
PASS_ENTRY = "\tpublish := block && a.store.StatePublished()\n\tif !publish && !tick {\n"
PASS_READERS = "\tif tick {\n\t\ta.logUnclassified(state.Held, judged.issues)\n"


def require_once(source: str, anchor: str) -> str:
    if source.count(anchor) != 1:
        raise ValueError(f"expected exactly one mutation site for {anchor!r}")
    return anchor


def replace_once(source: str, anchor: str, replacement: str) -> str:
    return source.replace(require_once(source, anchor), replacement, 1)


def go_function(source: str, signature: str) -> str:
    start = source.index(require_once(source, "\nfunc " + signature + "("))
    end = source.index("\n}\n", start) + len("\n}\n")
    return source[start:end]


def tick_wake(current: str, old: str) -> str:
    send = require_once(
        go_function(old, "(a *Admission) tickWake"),
        "\t_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.TickNotice, Held: read.held,\n"
        "\t\tBlocked: read.blocked, Silent: read.silent, Slots: read.slots}, a.project, a.now())\n",
    )
    # Keep the candidate's slot reading and log. The old wake's other diagnostics
    # are not needed to drive the tick through admission and the outbox.
    send = send.replace("read.held", "state.Held").replace("read.blocked", "state.Blocked")
    send = send.replace("Silent: read.silent, Slots: read.slots", f'Slots: reading, Reason: "{TICK_REASON}"')
    current = replace_once(
        current,
        "\t\tif err := a.logSlotsReading(ctx, tx, in); err != nil {\n\t\t\treturn err\n\t\t}\n",
        "\t\treading, err := a.logSlotsReading(ctx, tx, in)\n"
        "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n"
        + "".join("\t" + line for line in send.splitlines(keepends=True))
        + "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n",
    )
    reading = go_function(current, "(a *Admission) logSlotsReading")
    returning = replace_once(reading, "in blockers.SlotsInputs) error {", "in blockers.SlotsInputs) (*record.SlotsReading, error) {")
    for action in ("open the savepoint the slots reading is read under", "release the savepoint of the slots reading"):
        error_return = f'return fmt.Errorf("{action}: %w", err)'
        returning = replace_once(returning, error_return, error_return.replace("return ", "return nil, ", 1))
    returning = replace_once(returning, "return errors.Join(", "return nil, errors.Join(")
    returning = replace_once(returning, "\t\treturn nil\n", "\t\treturn nil, nil\n")
    returning = replace_once(returning, "\treturn nil\n}", "\treturn &reading, nil\n}")
    return replace_once(current, reading, returning)


def triage_wake(current: str, old: str) -> str:
    handover = 'if err := a.queuePersonHandover(ctx, tx, observation.Key, "triage", "event"); err != nil {\n'
    send = require_once(
        go_function(old, "(a *operation) applyFact"),
        "\t\t} else if err := a.enqueue(ctx, tx, observation.Key, record.ControllerNotice{Kind: record.TriageNotice}, a.now()); err != nil {\n"
        "\t\t\treturn nil, nil, err\n",
    )
    return replace_once(
        current,
        "\tif observation.LabelledTriageRoot() && observation.LabelSetByPerson() {\n"
        "\t\t" + handover + "\t\t\treturn err\n\t\t}\n\t}\n",
        "\tif observation.LabelledTriageRoot() {\n"
        "\t\tif observation.LabelSetByPerson() {\n"
        "\t\t\t" + handover + "\t\t\t\treturn err\n\t\t\t}\n"
        + send.replace("return nil, nil, err", "return err")
        + "\t\t}\n\t}\n",
    )


def owed_todo_wake(source: str) -> str:
    helper = go_function(source, "(a *operation) wakeForOwedTodo")
    return replace_once(
        helper,
        "\theld, covered, err := record.HeldTodoWake(ctx, tx, a.project)\n"
        "\tif err != nil || held.ID == 0 {\n\t\treturn err\n\t}\n"
        "\tvar session string\n"
        "\tif !covered {\n"
        "\t\tsession, err = a.store.ControllerSession(ctx, tx, a.project)\n"
        "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n",
        "\theld, err := record.HeldTodoWake(ctx, tx, a.project)\n"
        "\tif err != nil || held.ID == 0 {\n\t\treturn err\n\t}\n"
        "\tsession, err := a.store.ControllerSession(ctx, tx, a.project)\n"
        "\tif err != nil {\n\t\treturn err\n\t}\n",
    )


def todo_wake(current: str, old: str) -> str:
    delay = require_once(old, "\nconst todoWakeDelay = 30 * time.Second\n")
    current = replace_once(
        current,
        '\t\tif observation.Status == "todo" && !reparents {\n'
        "\t\t\ta.fact.owes, a.fact.wrote = true, record.RecordsWritten(ctx)\n"
        "\t\t\treturn nil\n\t\t}\n",
        '\t\tif observation.Status == "todo" {\n'
        "\t\t\tnow := a.now()\n"
        "\t\t\tif !reparents {\n"
        "\t\t\t\ta.fact.owes, a.fact.wrote = true, record.RecordsWritten(ctx)\n"
        "\t\t\t\treturn a.holdTodoWake(ctx, tx, observation.Key, now)\n"
        "\t\t\t}\n"
        "\t\t\tif err := a.promoteWritten(ctx, tx); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n"
        "\t\t\tjudged, err := a.finalJudgement(ctx, tx)\n"
        "\t\t\tif err != nil || !a.slotFree(judged) {\n\t\t\t\treturn err\n\t\t\t}\n"
        "\t\t\t_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.TodoNotice}, observation.Key, now.Add(todoWakeDelay))\n"
        "\t\t\treturn err\n\t\t}\n",
    )
    current = replace_once(
        current,
        PASS_ENTRY + "\t\treturn nil\n\t}\n",
        PASS_ENTRY
        + "\t\treturn a.wakeForOwedTodo(ctx, tx, func() (*passJudgement, error) { return a.finalJudgement(ctx, tx) })\n"
        "\t}\n",
    )
    current = replace_once(
        current,
        PASS_READERS,
        "\tif err := a.wakeForOwedTodo(ctx, tx, func() (*passJudgement, error) { return judged, nil }); err != nil {\n"
        "\t\treturn err\n\t}\n" + PASS_READERS,
    )
    return current + delay + go_function(old, "(a *Admission) slotFree")


def slot_free_wake(current: str, old: str) -> str:
    # Both old release paths already record their issue keys in moves.taken.
    current = replace_once(current, "\tlast *passJudgement\n}", "\tlast *passJudgement\n\treleasedForWake string\n}")
    log = "\tvar moves passMoves\n\tdefer a.logPassMoves(ctx, &moves)\n"
    current = replace_once(
        current, log,
        log + "\tdefer func() {\n"
        '\t\tif a.releasedForWake == "" && len(moves.taken) > 0 {\n'
        "\t\t\ta.releasedForWake = moves.taken[0].Issue\n"
        "\t\t}\n\t}()\n",
    )
    current = replace_once(current, PASS_ENTRY, PASS_ENTRY.replace("&& !tick", '&& !tick && a.releasedForWake == ""'))
    current = replace_once(
        current, PASS_READERS,
        "\tif err := a.wakeForFreeSlot(ctx, tx, a.releasedForWake, judged); err != nil {\n"
        "\t\treturn err\n\t}\n" + PASS_READERS,
    )
    helper = go_function(old, "(a *Admission) wakeForFreeSlot")
    helper = replace_once(helper, "released []string, final func() (*passJudgement, error)", "released string, judged *passJudgement")
    helper = replace_once(
        helper,
        "\tif len(released) == 0 {\n\t\treturn nil\n\t}\n"
        "\tjudged, err := final()\n\tif err != nil || !a.slotFree(judged) {\n\t\treturn err\n\t}\n"
        "\t_, err = ",
        '\tif released == "" || !a.slotFree(judged) {\n\t\treturn nil\n\t}\n\t_, err := ',
    )
    return current + replace_once(helper, "released[0]", "released") + go_function(old, "(a *Admission) slotFree")


WAKE_CONTROLS = {
    "tick-wake": ("TickNotice", tick_wake),
    "triage-wake": ("TriageNotice", triage_wake),
    "todo-wake": ("TodoNotice", todo_wake),
    "slot-free-wake": ("SlotFreeNotice", slot_free_wake),
}


def permit_publish(source: str, kind: str, reason: str = "") -> str:
    # Leave the shared kind list, boot cleanup, and delivery report handling alone.
    call = "\tif payload.Kind == record.ParkedDecisionNotice || "
    gate = "isRetiredControllerNotice(payload.Kind)"
    still_retired = f"payload.Kind != record.{kind}"
    if reason:
        still_retired = f'({still_retired} || payload.Reason != "{reason}")'
    return replace_once(source, call + gate + " {\n", call + f"({gate} && {still_retired}) {{\n")


def scratch_file(scratch: Path, relative: str) -> Path:
    path = scratch / relative
    if path.resolve(strict=True) != path or not path.is_file() or path.stat().st_nlink != 1:
        raise ValueError(f"expected a regular scratch file without links: {path}")
    for parent in path.parents:
        for name in (".git", ".jj"):
            metadata = parent / name
            if metadata.exists() or metadata.is_symlink():
                raise ValueError(f"the mutation requires a scratch copy without repository metadata: {metadata}")
    return path


def main() -> None:
    parser = ArgumentParser(description=__doc__)
    parser.add_argument("origin", type=Path, help=f"source repository containing {BASE}")
    parser.add_argument("scratch", type=Path, help="fresh copy of the passing candidate, without .git or .jj")
    parser.add_argument("control", choices=(*WAKE_CONTROLS, "queued-tick", "published-tick"))
    args = parser.parse_args()
    origin, scratch = args.origin.resolve(strict=True), args.scratch.resolve(strict=True)
    if not origin.is_dir() or not scratch.is_dir() or origin == scratch or origin in scratch.parents or scratch in origin.parents:
        parser.error("origin and scratch must be separate directories")

    def read_base(path: str) -> str:
        return check_output(["git", "-C", str(origin), "show", f"{BASE}:{path}"], encoding="utf-8")

    edits = []

    def edit(relative: str, change) -> None:
        path = scratch_file(scratch, relative)
        original = path.read_bytes().decode("utf-8")
        edits.append((path, relative, original, change(original)))

    control = args.control
    if control in WAKE_CONTROLS:
        kind, restore = WAKE_CONTROLS[control]
        old = read_base(ADMIT)
        edit(ADMIT, lambda current: restore(current, old))
        if control == "todo-wake":
            owed = read_base(OWED)
            edit(OWED, lambda current: current
                 + go_function(owed, "(a *Admission) holdTodoWake")
                 + owed_todo_wake(owed))
        reason = TICK_REASON if control == "tick-wake" else ""
        edit(OUTBOX, lambda current: permit_publish(current, kind, reason))
    elif control == "queued-tick":
        edit(OUTBOX, lambda current: permit_publish(current, "TickNotice"))
    else:
        boot = (
            "\tif workflow != nil {\n"
            "\t\twithdraw, cancel := bootBudget(pg.Worker(ctx, pg.ClassSupervise))\n"
            "\t\tworkflow.outbox.withdrawRetiredControllerNotices(withdraw)\n"
            "\t\tcancel()\n\t}\n"
        )
        withdrawal = "r.withdrawRetiredControllerNotices(ctx)\n"
        edit(DAEMON + "daemon_api.go", lambda current: replace_once(current, boot, ""))
        edit(OUTBOX, lambda current: replace_once(current, "\n\t" + withdrawal, "\n"))
        edit(DAEMON + "outbox_lanes.go", lambda current: replace_once(
            current, "\t\t\t\tcase <-withdrawal:\n\t\t\t\t\t" + withdrawal, "\t\t\t\tcase <-withdrawal:\n",
        ))

    # Validate every path and anchor before writing any file.
    for path, relative, before, after in edits:
        path.write_bytes(after.encode("utf-8"))
        stdout.writelines(unified_diff(before.splitlines(keepends=True), after.splitlines(keepends=True),
                                       f"a/{relative}", f"b/{relative}"))


if __name__ == "__main__":
    main()
