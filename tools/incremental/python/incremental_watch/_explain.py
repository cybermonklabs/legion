"""The record of a stage in words for the user."""

from __future__ import annotations

from incremental_watch._stage import Record

NOT_WATCHED_YET = (
    "this stage was not watched yet: what it uses and does not declare is known after its next run"
)
OF_PROGRAMS = "variables of started programs are not compared"


def explain(record: Record | None) -> list[str]:
    """What a stage used and does not declare, one line for each, with what declares it. None is
    the record of a stage that ran before stages were watched."""
    if record is None:
        return [NOT_WATCHED_YET]
    earlier = set(record["earlier"])
    lines = list[str]()
    for path in record["files"]:
        lines.append(_find(path, "it read", f"pipeline.input({path!r})", earlier))
    for path in record["left"]:
        lines.append(f"{path}: it read and changed this file; another change of it runs the stage")
    for path in record["dirs"]:
        lines.append(_find(path, "it listed", f"pipeline.input({path!r})", earlier))
    for path in record["links"]:
        lines.append(_find(path, "it looked whether this is there", None, earlier))
    for name in record["of_project"]:
        lines.append(f"the variable {name}: it asked for its value; make it a parameter")
    lines += record["missed"]
    if record["programs"]:
        lines.append(OF_PROGRAMS)
    return lines


def _find(path: str, how: str, declares: str | None, earlier: set[str]) -> str:
    if path in earlier:
        how = "a stage before it in the same process used this, and a module can have kept it"
    is_outside = path.startswith("/")
    if declares is None or is_outside:
        return f"{path}: {how}"
    return f"{path}: {how}; {declares} declares it"
