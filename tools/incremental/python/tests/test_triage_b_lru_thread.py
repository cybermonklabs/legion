"""What a cached function of a library keeps counts for a later stage where the function looked at
the file itself, also where it had another thread make the look for it."""

from __future__ import annotations

import pathlib
import sys
import textwrap
import types
from collections.abc import Callable, Iterator

import pytest

import incremental_watch as watch
from incremental_watch import _c_code, _hooks, _kept, _stage

type Work = Callable[[], object]
type Finish = Callable[[Work], watch.Record]


@pytest.fixture
def root(tmp_path: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> pathlib.Path:
    made = tmp_path / "project"
    made.mkdir()
    (made / "table.txt").write_text("old")
    monkeypatch.chdir(made)
    monkeypatch.syspath_prepend(made)
    return made


@pytest.fixture
def stage(root: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> Iterator[Finish]:
    """As `test_watch_kept.py` has it."""
    monkeypatch.setattr(_c_code, "_looked_at", {*sys.modules})
    monkeypatch.setattr(_c_code, "_owners", {})
    monkeypatch.setattr(_stage, "_earlier", _stage.Seen())
    monkeypatch.setattr(_stage, "_ended", (), raising=False)
    monkeypatch.setattr(_stage, "_kept", _kept.Kept(_hooks.is_of_project))
    watch.install(own=[root / "host"])

    def run(work: Work) -> watch.Record:
        watch.begin(str(root), str(root / ".scratch"))
        try:
            work()
        finally:
            watch.pause()
        return watch.finish_stage()

    yield run
    watch.pause()


def library(root: pathlib.Path, monkeypatch: pytest.MonkeyPatch, source: str) -> types.ModuleType:
    """A module of a library, as `test_watch_kept.py` loads one."""
    module = types.ModuleType("triage_b_tables")
    module.__file__ = f"{sys.prefix}/lib/triage_b_tables.py"
    monkeypatch.setitem(sys.modules, "triage_b_tables", module)
    exec(compile(textwrap.dedent(source), module.__file__, "exec"), vars(module))
    return module


def ask_for_all() -> object:
    """With these it can get at all that each module has."""
    return sys.modules, vars


@pytest.mark.parametrize("by", ["itself", "another thread"])
def test_triage_b_what_a_cached_function_of_a_library_read_counts_for_a_later_stage(
    by: str, root: pathlib.Path, stage: Finish, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The first stage calls the cached `text`, which reads table.txt, by itself or by a thread that it
    starts and waits for. The second stage can get the text from the cache without a look: table.txt
    counts for it (`earlier`). Else a host keeps the second stage where table.txt changed."""
    tables = library(root, monkeypatch, """
        import functools, threading
        def _read(path, into):
            into.append(open(path).read())
        @functools.lru_cache
        def text(path, by):
            into = []
            if by == "itself":
                _read(path, into)
            else:
                reader = threading.Thread(target=_read, args=(path, into))
                reader.start()
                reader.join()
            return into[0]
        """)
    first = stage(lambda: tables.text("table.txt", by))
    assert first["files"] == ["table.txt"], first
    later = stage(ask_for_all)
    assert tables.text("table.txt", by) == "old"
    assert later["earlier"] == ["table.txt"], (
        f"WRONG KEEP: {by}: the cached text of table.txt is in the library for the later stage, and its record"
        f" does not name table.txt (earlier {later['earlier']}): a host keeps it where table.txt changed"
    )
