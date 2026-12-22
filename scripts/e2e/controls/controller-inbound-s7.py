"""Restore one historical send in a scratch copy and print the source diff."""

from difflib import unified_diff
from pathlib import Path
from subprocess import check_output
from sys import argv, stdout


BASE = "0830f000a127"
WORKFLOW = "packages/daemon/internal/workflow/engine_claim_failure.go"
PAUSE = "packages/daemon/internal/pause/pause.go"
PAUSE_STORE = "packages/daemon/internal/store/pause.go"
CUTOVER = "packages/daemon/internal/daemon/outbox_controller_cutover.go"
CASES = ["record.ProjectPausedNotice", "record.ProjectResumedNotice", '"worker-died"']


def replace_once(source: str, anchor: str, replacement: str) -> str:
    if source.count(anchor) != 1:
        raise ValueError(f"expected exactly one mutation site for {anchor!r}")
    return source.replace(anchor, replacement, 1)


def old_function(source: str, signature: str) -> str:
    start = source.index("\nfunc " + signature + "(")
    end = source.index("\n}\n", start) + len("\n}\n")
    return source[start:end]


def root_death(current: str, old: str) -> str:
    send = "\t\treturn intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(died))\n"
    root = old.index("\tif claim.IsTreeArchitect(fact.Role, issue.Key, issue.Tree) {\n")
    end = old.index(send, root)
    return replace_once(
        current,
        "\t\treturn intake.Result{}, e.queueRootArchitectDeath(ctx, tx, *issue, died)\n",
        "\t\tif err := e.queueRootArchitectDeath(ctx, tx, *issue, died); err != nil {\n"
        "\t\t\treturn intake.Result{}, err\n"
        "\t\t}\n"
        "\t\tif issue.Phase == phase.Done {\n\t\t\treturn intake.Result{}, nil\n\t\t}\n"
        + old[end : end + len(send)],
    )


def pause_or_resume(current: str, old: str, control: str) -> str:
    beginning = control == "pause"
    notice = "pausedNotice" if beginning else "resumedNotice"
    before_request = "\treq := store.PauseRequest{" if beginning else "\tat := s.now()\n\tvar held []record.PauseHeldRow\n"
    anchor = "\tvar (\n\t\tpause store.Pause\n" if beginning else "\tvar resumed store.Resumed\n"
    decision = "\ttell, err := s.tellsController(ctx, by)\n\tif err != nil {\n"
    start = old.index(decision, old.index("\nfunc (s *Service) " + control.capitalize() + "("))
    decision = old[start : old.index("\n\t}\n", start) + len("\n\t}\n")]
    assignment = f"\tif tell {{\n\t\treq.Notice = {notice}\n\t}}\n"
    if old.count(assignment) != 1:
        raise ValueError(f"could not find the historical {notice} assignment")
    start_of_transaction = (
        "\terr := store.Transact(pg.InClass(ctx, pg.ClassFacts)" if beginning
        else "\terr := store.Transact(ctx, s.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {\n\t\tvar err error\n\t\tif resumed,"
    )
    current = replace_once(current, before_request, decision + before_request)
    current = replace_once(current, anchor, assignment + anchor)
    current = replace_once(current, start_of_transaction, start_of_transaction.replace("err :=", "err =", 1))
    return current + "".join(old_function(old, signature) for signature in (
        "(s *Service) tellsController", notice, "pauseRow", "actor",
    ))


def pause_store(current: str, old: str, control: str) -> str:
    beginning = control == "pause"
    field_anchor = (
        "\tStopRow func(pause Pause, stop PauseStopClaim) (PauseRow, error)\n" if beginning
        else "\tMarkHeld func(ctx context.Context, tx pgx.Tx, held Pause) error\n"
    )
    request = old.index(f"type {control.capitalize()}Request struct {{\n")
    field_start = old.index("\tNotice func(", request)
    field = old[field_start : old.index("\n", field_start) + 1]
    current = replace_once(current, field_anchor + "}\n", field_anchor + field + "}\n")

    before_return = (
        "\t\t\tstops = append(stops, stop)\n\t\t}\n" if beginning
        else "\t\tif out.Clocks, err = SetProjectResumeClocksTx(ctx, tx, token, req.At); err != nil {\n\t\t\treturn err\n\t\t}\n"
    )
    method = old_function(old, "(s *Store) " + control.capitalize())
    hook_start = method.index("\t\tif req.Notice != nil {\n")
    hook = method[hook_start : method.index("\n\t\t}\n", hook_start) + len("\n\t\t}\n")]
    current = replace_once(current, before_return + "\t\treturn nil\n", before_return + hook + "\t\treturn nil\n")
    return current + old_function(old, "queuePauseNotice")


def main() -> None:
    origin, scratch, control = argv[1:]
    origin, scratch = Path(origin).resolve(), Path(scratch).resolve()
    if origin == scratch or (scratch / ".git").exists() or (scratch / ".jj").exists():
        raise ValueError("the mutation requires a scratch copy without repository metadata")
    handler, skip_case = {
        "root-death": (WORKFLOW, CASES[2]),
        "pause": (PAUSE, CASES[0]),
        "resume": (PAUSE, CASES[1]),
    }[control]

    def read_base(path: str) -> str:
        return check_output(["git", "-C", str(origin), "show", f"{BASE}:{path}"], text=True)

    old = read_base(handler)
    current = (scratch / handler).read_text()
    edits = [(handler, current, root_death(current, old) if control == "root-death" else pause_or_resume(current, old, control))]
    if control != "root-death":
        current = (scratch / PAUSE_STORE).read_text()
        edits.append((PAUSE_STORE, current, pause_store(current, read_base(PAUSE_STORE), control)))
    converter = (scratch / CUTOVER).read_text()
    decision = ("\tnotice := record.ControllerNotice(original.Notice)\n"
                "\tif !isRetiredControllerNotice(notice.Kind) {\n")
    bypass = replace_once(converter, decision, decision.replace(
        "!isRetiredControllerNotice(notice.Kind)", f"notice.Kind == {skip_case} || !isRetiredControllerNotice(notice.Kind)"))
    decision = "\tif !isRetiredControllerNotice(notice.Kind) {\n\t\treturn false, nil\n"
    bypass = replace_once(bypass, decision, decision.replace(
        "!isRetiredControllerNotice(notice.Kind)", f"notice.Kind == {skip_case} || !isRetiredControllerNotice(notice.Kind)"))
    edits.append((CUTOVER, converter, bypass))

    print(f"Restored {control} from {BASE}; bypassed only {skip_case} in the cutover.")
    for path, before, after in edits:
        (scratch / path).write_text(after)
        stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), path, path))


if __name__ == "__main__":
    main()
