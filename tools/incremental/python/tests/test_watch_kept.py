"""What a stage looked at counts for the later ones of its process where it left something there."""

from __future__ import annotations

import os
import pathlib
import shutil
import subprocess
import sys
import textwrap
import types
from collections.abc import Callable, Iterator

import pytest

import incremental_watch as watch
from incremental_watch import _hooks, _kept, _stage

type Work = Callable[[], object]
type Finish = Callable[[Work], watch.Record]

# Each keeps the text of a file in another way. `use` gives it, and reads it once at most.
WAYS = {
    "a name of the module": """
        text = None
        def use():
            global text
            if text is None:
                text = open("table.txt").read()
            return text
        """,
    "a dictionary": """
        texts = {}
        def use():
            if "table" not in texts:
                texts["table"] = open("table.txt").read()
            return texts["table"]
        """,
    "a set in a dictionary in a list": """
        texts = [{"all": set()}]
        def use():
            if not texts[0]["all"]:
                texts[0]["all"].add(open("table.txt").read())
            return min(texts[0]["all"])
        """,
    "another value for the same key": """
        texts = {"table": None}
        def use():
            texts["table"] = texts["table"] or open("table.txt").read()
            return texts["table"]
        """,
    "a cached function": """
        import functools
        @functools.cache
        def use():
            return open("table.txt").read()
        """,
    "a cached method": """
        import functools
        class Table:
            @staticmethod
            @functools.lru_cache
            def text():
                return open("table.txt").read()
        use = Table.text
        del Table.text
        """,
    "a class": """
        class Table:
            text = None
        def use():
            if Table.text is None:
                Table.text = open("table.txt").read()
            return Table.text
        """,
    "an object": """
        class Table:
            def __init__(self):
                self.text = None
        table = Table()
        def use():
            if table.text is None:
                table.text = open("table.txt").read()
            return table.text
        """,
    "an object with slots": """
        class Table:
            __slots__ = ("text",)
        table = Table()
        table.text = None
        def use():
            if table.text is None:
                table.text = open("table.txt").read()
            return table.text
        """,
    "a closure": """
        def once():
            text = None
            def use():
                nonlocal text
                if text is None:
                    text = open("table.txt").read()
                return text
            return use
        use = once()
        """,
    "a default argument": """
        def use(texts=[]):
            if not texts:
                texts.append(open("table.txt").read())
            return texts[0]
        """,
    "an attribute of a function": """
        def use():
            if not hasattr(use, "text"):
                use.text = open("table.txt").read()
            return use.text
        """,
    "an array of the same size": """
        text = bytearray(3)
        def use():
            if text == bytes(3):
                text[:] = open("table.txt", "rb").read()
            return text.decode()
        """,
    "a context variable": """
        import contextvars
        text = contextvars.ContextVar("text", default=None)
        def use():
            if text.get() is None:
                text.set(open("table.txt").read())
            return text.get()
        """,
    "a variable": """
        import os
        def use():
            if "TABLE" not in os.environ:
                os.environ["TABLE"] = open("table.txt").read()
            return os.environ["TABLE"]
        """,
}


@pytest.fixture
def root(tmp_path: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> pathlib.Path:
    made = tmp_path / "project"
    made.mkdir()
    (made / "table.txt").write_text("old")
    (made / "own.txt").write_text("own")
    monkeypatch.chdir(made)
    monkeypatch.syspath_prepend(made)
    monkeypatch.delenv("TABLE", raising=False)
    return made


@pytest.fixture
def stage(root: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> Iterator[Finish]:
    monkeypatch.setattr(_stage, "_earlier", _stage.Seen())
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


def read_own() -> str:
    return open("own.txt").read()


@pytest.fixture
def load(root: pathlib.Path, monkeypatch: pytest.MonkeyPatch) -> Callable[..., types.ModuleType]:
    def load(source: str, name: str = "tables", file: str | None = None) -> types.ModuleType:
        module = types.ModuleType(name)
        module.__file__ = file or str(root / f"{name}.py")
        monkeypatch.setitem(sys.modules, name, module)
        exec(compile(textwrap.dedent(source), module.__file__, "exec"), vars(module))
        return module

    return load


@pytest.mark.parametrize("way", WAYS)
def test_what_a_module_keeps_counts_for_a_later_stage(
    way: str, stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    tables = load(WAYS[way])
    texts = list[str]()
    records = [stage(lambda: texts.append(tables.use())) for _ in range(2)]
    assert texts == ["old", "old"]
    assert [record["files"] for record in records] == [["table.txt"], ["table.txt"]]
    assert [record["earlier"] for record in records] == [[], ["table.txt"]]
    assert [record["as_of"] for record in records] == [{}, {"table.txt": records[0]["began"]}]


@pytest.mark.parametrize("way", WAYS)
def test_what_no_module_keeps_does_not(
    way: str, stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    load(WAYS[way])
    assert stage(read_own)["files"] == ["own.txt"]
    assert stage(lambda: None)["files"] == []


def test_a_class_keeps_it_for_whoever_imports_the_class(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    before = load("Table = None", "before_tables")
    tables = load(WAYS["a class"])
    before.Table = tables.Table
    stage(tables.use)
    assert stage(tables.use)["files"] == ["table.txt"]


def test_a_stage_can_put_what_it_read_into_a_module(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    settings = load("level = None", "settings")
    stage(lambda: setattr(settings, "level", read_own()))
    assert stage(lambda: settings.level)["files"] == ["own.txt"]


def test_a_module_that_a_stage_imports_can_keep_what_it_reads(
    root: pathlib.Path, stage: Finish, monkeypatch: pytest.MonkeyPatch
) -> None:
    (root / "late_settings.py").write_text("text = open('table.txt').read()\n")
    monkeypatch.delitem(sys.modules, "late_settings", raising=False)
    stage(lambda: __import__("late_settings"))
    assert stage(lambda: __import__("late_settings").text)["files"] == ["table.txt"]
    monkeypatch.delitem(sys.modules, "late_settings")


def test_a_library_on_the_way_to_a_look_can_keep_it(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    library = load(WAYS["a dictionary"], "keeper", f"{sys.prefix}/lib/keeper.py")
    stage(library.use)
    assert stage(library.use)["files"] == ["table.txt"]
    stage(read_own)
    assert stage(library.use)["files"] == ["table.txt"]


def test_what_was_imported_before_a_stage_is_no_change(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    stage(read_own)
    load("text = 'new'", "between")
    stage(read_own)
    assert stage(lambda: None)["files"] == []


def test_what_a_stage_changed_without_a_look_is_no_change_for_the_next(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    counter = load("done = []", "counter")
    stage(lambda: counter.done.append(read_own()))
    stage((lambda: open("table.txt").read()))
    assert stage(lambda: None)["files"] == ["own.txt"]


def test_a_stage_that_failed_can_leave_something_too(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    tables = load(WAYS["a dictionary"])

    def fails(work: Work) -> None:
        work()
        raise RuntimeError

    for work in (read_own, tables.use):
        with pytest.raises(RuntimeError):
            stage(lambda work=work: fails(work))
    assert stage(tables.use)["files"] == ["table.txt"]


def test_where_there_is_too_much_to_compare_it_counts(
    stage: Finish, load: Callable[..., types.ModuleType], monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(_kept, "_MOST", 10)
    stage(read_own)
    assert stage(lambda: None)["files"] == ["own.txt"]


def test_the_code_of_what_a_module_holds_does_not_run(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    source = """
        def fails(self, *given):
            raise RuntimeError("nobody may ask")
        class Mapping(dict):
            values = items = __len__ = __iter__ = fails
        class Proxy:
            __slots__ = ("inner",)
            __class__ = property(fails)
            __getattr__ = __eq__ = __bool__ = fails
        both = Mapping(), Proxy()
        """
    load(source, "strict")
    stage(read_own)
    assert stage(lambda: None)["files"] == []


def test_the_other_hooks_of_the_process_hear_nothing_of_it(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    heard = list[str]()
    is_on = True
    sys.addaudithook(lambda event, _: heard.append(event) if is_on else None)
    load(WAYS["a dictionary"])
    stage(read_own)
    is_on = False
    assert "open" in heard
    assert "builtins.id" not in heard


def test_each_module_is_gone_through_once_at_a_begin(
    stage: Finish, load: Callable[..., types.ModuleType], monkeypatch: pytest.MonkeyPatch
) -> None:
    load(WAYS["a dictionary"])
    stage(lambda: None)
    done = list[object]()
    state = _kept._state

    def counted(space: _kept._Space, seen: set[int]) -> list[int]:
        done.append(space.get("__name__"))
        return state(space, seen)

    monkeypatch.setattr(_kept, "_state", counted)
    stage(lambda: None)
    load(WAYS["a class"], "later_tables")
    stage(lambda: None)
    assert done == ["later_tables"]
    assert stage(read_own)["files"] == ["own.txt"]
    assert stage(lambda: None)["files"] == []


def test_what_only_an_earlier_stage_used_is_said(
    stage: Finish, load: Callable[..., types.ModuleType], monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("LEVEL", "1")
    monkeypatch.setenv("OTHER", "1")
    settings = load("variables = {}", "settings")

    def work() -> None:
        settings.variables.update(os.environ)
        os.environ.get("LEVEL")
        os.environ.get("OTHER")
        shutil.which("cat")

    first, second = stage(work), stage(lambda: os.environ.get("OTHER"))
    keys = ("earlier_variables", "earlier_searched", "earlier_missed")
    assert [first[key] for key in keys] == [[], [], []]
    assert [second[key] for key in keys] == [["LEVEL"], ["cat"], first["missed"]]


def test_a_large_array_counts_as_changed(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    load("many = bytearray(1 << 20)", "large")
    stage(read_own)
    assert stage(lambda: None)["files"] == ["own.txt"]


def test_a_copy_of_all_variables_is_said_later_if_a_module_has_it(
    stage: Finish, load: Callable[..., types.ModuleType]
) -> None:
    settings = load("import os\nvariables = {}\ndef use(): return dict(os.environ)", "settings")
    assert stage(settings.use)["missed"] != []
    assert stage(lambda: None)["missed"] == []
    stage(lambda: settings.variables.update(settings.use()))
    assert stage(lambda: None)["missed"] != []


def test_a_class_that_came_without_its_module_keeps_what_it_read(root: pathlib.Path) -> None:
    pytest.importorskip("cloudpickle")
    program = """
        import cloudpickle, os, pickle
        import incremental_watch as watch
        class Table:
            text = None
            @classmethod
            def use(cls):
                cls.text = cls.text or open("table.txt").read()
        sent = cloudpickle.dumps(lambda: Table.use()), cloudpickle.dumps(lambda: open("own.txt").read())
        del Table
        cloudpickle.cloudpickle._DYNAMIC_CLASS_TRACKER_BY_CLASS.clear()
        cloudpickle.cloudpickle._DYNAMIC_CLASS_TRACKER_BY_ID.clear()
        watch.install(own=[])
        table, own = map(pickle.loads, sent)
        for work in (own, table, own, table):
            watch.begin(os.getcwd(), "/tmp")
            work()
            print(watch.finish_stage()["files"])
    """
    done = subprocess.run(
        [sys.executable, "-c", textwrap.dedent(program)],
        env={"PYTHONPATH": ":".join(sys.path)},
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    assert done.stdout.splitlines() == [
        "['own.txt']",
        "['table.txt']",
        "['own.txt', 'table.txt']",
        "['table.txt']",
    ]
