"""Where nobody can look at a path as the stage ends, the record holds the last part of the way there
in its place. That part is looked at only then. A list that the stage made of a directory that could be
looked at while it ran is what it ran on, whatever that way is at its end."""

from __future__ import annotations

import os
import pathlib
import sys
from collections.abc import Callable, Iterator

import pytest

import incremental_watch as watch
from incremental_watch import _c_code, _hooks, _stage

type Finish = Callable[..., watch.Record]


@pytest.fixture
def root(tmp_path: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> pathlib.Path:
    made = tmp_path / "project"
    made.mkdir()
    monkeypatch.chdir(made)
    return made


@pytest.fixture
def stage(root: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> Iterator[Finish]:
    """One stage in this process, as `test_watch_stage.py` has it, and its record."""
    monkeypatch.setattr(_stage, "_earlier", _stage.Seen())
    monkeypatch.setattr(_stage, "_ended", None if _stage._ended is None else ())
    monkeypatch.setattr(_stage, "_kept", _stage.Kept(_hooks.is_of_project))
    monkeypatch.setattr(_c_code, "_looked_at", {*sys.modules})
    monkeypatch.setattr(_c_code, "_owners", {})
    monkeypatch.setattr(_stage, "_started", {})
    watch.install(own=[root / "host"])

    def run(work: Callable[[], object]) -> watch.Record:
        watch.begin(str(root), str(root / ".scratch"), [], [], [])
        try:
            work()
        finally:
            watch.pause()
        return watch.finish_stage([])

    yield run
    watch.pause()


def test_triage_b_a_list_that_the_stage_made_is_not_replaced_by_a_way_that_came_after_it(
    root: pathlib.Path, stage: Finish
) -> None:
    """The stage lists `l/sub`, which holds `x`. After that, and before the stage ends, somebody puts a
    link to itself in the place of `l`. Nobody can look at `l/sub` then. The stage never ran on that
    link: a record that names the link in place of the list lets a host keep the stage for as long as
    the link stays, although the stage would find nothing in `l/sub` now."""
    (root / "l/sub").mkdir(parents=True)
    (root / "l/sub/x").write_text("x")

    def work() -> None:
        assert os.listdir("l/sub") == ["x"]
        with _hooks.quiet():  # somebody else: nobody hears it
            os.rename("l", "l.old")
            os.symlink("l", "l")

    record = stage(work)
    with pytest.raises(OSError):
        os.lstat(root / "l/sub")
    in_place = [link for link in record.get("links", []) if link == "l"]
    assert "l/sub" in record.get("dirs", []) or not in_place, (
        "WRONG KEEP: the stage listed l/sub (it held x); somebody put a link to itself at l before the stage"
        f" ended; the record names the link l in place of that list (dirs {record.get('dirs')}, links"
        f" {record.get('links')}, got {record.get('got')}), so a host keeps the stage while that link stays,"
        " which the stage never saw"
    )
