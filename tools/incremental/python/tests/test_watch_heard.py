"""Which code runs: that of a library is heard once, and that of the project once in each stage."""

from __future__ import annotations

import gc
import os
import pathlib
import subprocess
import sys
import textwrap
import types
import weakref
from collections.abc import Callable, Iterator

import pytest

from incremental_watch import _heard

EVENTS = sys.monitoring.events


class Told:
    """Code whose file is called so is a library's."""

    def __init__(self) -> None:
        self.started = list[str]()
        self.asked = list[str]()
        self.lines = list[int]()

    def is_of_library(self, code: types.CodeType) -> bool:
        self.asked.append(code.co_name)
        return code.co_filename != "own.py"

    def starts(self, code: types.CodeType) -> None:
        assert sys._getframe(2).f_code is code
        self.started.append(code.co_name)

    def comes_to(self, code: types.CodeType, line: int) -> bool:
        self.lines.append(line)
        return True


def made(source: str, file: str = "own.py") -> dict[str, Callable[..., object]]:
    space = dict[str, Callable[..., object]]()
    exec(compile(textwrap.dedent(source), file, "exec"), space)
    return space


@pytest.fixture
def heard(monkeypatch: pytest.MonkeyPatch) -> Iterator[_heard.Heard]:
    """One with tools of its own: the package's own one keeps those that it took."""
    monkeypatch.setattr(_heard, "_FREE", (0, 2))
    one = _heard.Heard()
    yield one
    tools = sys.monitoring
    for tool in {one._new, one._known} - {-1}:
        tools.set_events(tool, 0)
        for event in (EVENTS.PY_START, EVENTS.PY_RESUME, EVENTS.PY_THROW, EVENTS.LINE):
            tools.register_callback(tool, event, None)
        tools.free_tool_id(tool)


def test_code_of_the_project_is_heard_once_in_each_stage(heard: _heard.Heard) -> None:
    own, told = made("def one(): return 1\ndef two(): return 2"), Told()
    for runs in ("one", "two", "one"), ("two",), (), ("one",):
        told.started.clear()
        assert heard.begin(told)
        for name in runs:
            own[name]()
        heard.end()
        assert list(dict.fromkeys(told.started)) == list(dict.fromkeys(runs))


def test_code_of_a_library_is_heard_once_in_the_process(heard: _heard.Heard) -> None:
    library, told = made("def reads(): return 1", "library.py"), Told()
    for _ in range(3):
        heard.begin(told)
        library["reads"]()
        heard.end()
    assert told.asked.count("reads") == 1
    assert told.started == []


def test_nothing_is_prepared_anew_for_another_stage(
    heard: _heard.Heard, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Which would take longer than many a stage."""
    told, asked = Told(), list[str]()
    heard.begin(told)
    heard.end()
    for name in ("restart_events", "set_events", "register_callback"):
        monkeypatch.setattr(sys.monitoring, name, lambda *_, name=name: asked.append(name))
    heard.begin(told)
    heard.end()
    monkeypatch.undo()
    assert asked == []


def test_what_ran_between_two_stages_is_heard_in_the_next_one(heard: _heard.Heard) -> None:
    own, told = made("def one(): return 1\ndef new(): return 2"), Told()
    heard.begin(told)
    own["one"]()
    heard.end()
    own["one"]()
    own["new"]()
    assert told.started == ["one"]
    heard.begin(told)
    own["one"]()
    own["new"]()
    assert told.started == ["one", "one", "new"]


def test_a_copy_of_some_code_is_heard_too(heard: _heard.Heard) -> None:
    """A host can send each stage its own. They are equal."""
    first, other = (made("def one(): return 1") for _ in range(2))
    assert first["one"].__code__ == other["one"].__code__
    told = Told()
    for _ in range(2):
        told.started.clear()
        heard.begin(told)
        first["one"]()
        other["one"]()
        heard.end()
        assert told.started == ["one", "one"]


def test_code_that_is_gone_is_not_held(heard: _heard.Heard) -> None:
    own, told = made("def one(): return 1"), Told()
    heard.begin(told)
    own["one"]()
    heard.end()
    code = weakref.ref(own["one"].__code__)
    own.clear()
    gc.collect()
    assert code() is None
    assert heard.begin(told)


def test_another_listener_hears_all_from_the_start(heard: _heard.Heard) -> None:
    library = made("def reads(): return 1", "library.py")
    for told in (Told(), Told()):
        heard.begin(told)
        library["reads"]()
        heard.end()
        assert "reads" in told.asked


def test_a_generator_is_heard_by_whatever_goes_on_with_it(heard: _heard.Heard) -> None:
    own = made("""
        def gives():
            while True:
                try:
                    yield 1
                except ValueError:
                    pass
        """)
    for goes_on in (next, lambda one: one.throw(ValueError())):
        waits, told = own["gives"](), Told()
        next(waits)
        for _ in range(2):
            told.started.clear()
            heard.begin(told)
            goes_on(waits)
            heard.end()
            assert set(told.started) == {"gives"}


def test_a_line_is_heard_in_each_stage(heard: _heard.Heard) -> None:
    own, told = made("def one():\n    a = 1\n    return a"), Told()
    heard.begin(told)
    heard.hears_lines(own["one"].__code__)
    for _ in range(2):
        told.lines.clear()
        heard.begin(told)
        own["one"]()
        own["one"]()
        heard.end()
        own["one"]()
        assert told.lines == [2, 3]


@pytest.mark.parametrize("taken", [0, 1, 2])
def test_two_tools_of_three_are_enough(
    taken: int, heard: _heard.Heard, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(_heard, "_FREE", (0, 1, 2))
    sys.monitoring.use_tool_id(taken, "another")
    own, told = made("def one(): return 1"), Told()
    try:
        for _ in range(2):
            assert heard.begin(told)
            own["one"]()
            heard.end()
    finally:
        sys.monitoring.free_tool_id(taken)
    assert told.started == ["one", "one"]


@pytest.mark.parametrize("taken", _heard._FREE)
def test_one_of_the_tools_that_python_names_for_nothing_can_be_taken(taken: int) -> None:
    program = f"""
import sys
from incremental_watch import _heard
sys.monitoring.use_tool_id({taken}, "another")
class Told:
    def is_of_library(self, code): return False
    def starts(self, code): print(code.co_name)
    def comes_to(self, code, line): return True
def work(): pass
assert _heard.heard.begin(Told())
work()
_heard.heard.stops()
"""
    done = subprocess.run([sys.executable, "-c", program], capture_output=True, text=True)
    assert "work" in done.stdout.splitlines(), done.stderr


def test_where_others_have_the_tools_nobody_is_told_until_they_give_one_back(
    heard: _heard.Heard,
) -> None:
    sys.monitoring.use_tool_id(0, "another")
    told = Told()
    try:
        assert not heard.begin(told)
        heard.end()
        assert sys.monitoring.get_tool(2) is None
    finally:
        sys.monitoring.free_tool_id(0)
    assert heard.begin(told)


REFUSED = """
import collections, sys
from incremental_watch import _heard

left = int(sys.argv[1])

def refuses(event, _):
    global left
    if event == "sys.monitoring.register_callback":
        left -= 1
        if left < 0:
            raise PermissionError("nobody listens here")

sys.addaudithook(refuses)
assert not _heard.heard.begin(None)
_heard.heard.end()
assert [sys.monitoring.get_tool(one) for one in range(6)] == [None] * 6
"""


@pytest.mark.parametrize("left", [0, 1, 5])
def test_who_lets_nobody_listen_stops_no_stage(left: int) -> None:
    """An audit hook of the user."""
    subprocess.run([sys.executable, "-c", REFUSED, str(left)], check=True)


def test_a_process_that_listens_ends_as_any_other_one() -> None:
    ends = """
import atexit, sys, threading
from incremental_watch import _heard

class Told:
    def is_of_library(self, code): return False
    def starts(self, code): ran.append(code.co_name)
    def comes_to(self, code, line): return True

class Last:
    def __del__(self): late()

def late(): return 1

ran, last = [], Last()
atexit.register(late)
_heard.heard.begin(Told())
"""
    done = subprocess.run([sys.executable, "-X", "dev", "-c", ends], capture_output=True, text=True)
    assert (done.returncode, done.stderr) == (0, "")


def test_nobody_is_told_after_the_end(heard: _heard.Heard) -> None:
    """Python runs code until its very end, when no module has its names any more."""
    own, told = made("def one():\n    a = 1\n    return a\ndef late(): return 1"), Told()
    heard.begin(told)
    own["one"]()
    heard.hears_lines(own["one"].__code__)
    heard.stops()
    events = sys.monitoring.events
    for tool in (heard._new, heard._known):
        for event in (events.PY_START, events.PY_RESUME, events.PY_THROW, events.LINE):
            assert sys.monitoring.register_callback(tool, event, None) is None
    own["one"](), own["late"]()
    assert told.started == ["one"]
    assert not heard.begin(told), "a stage that begins now is not heard"


def test_what_runs_most_often_is_not_heard_most_often(heard: _heard.Heard) -> None:
    own, told = made("def one(): return 1"), Told()
    for most in (2, 1, 1):  # in its first stage it is new, and the project's
        told.started.clear()
        heard.begin(told)
        for _ in range(1000):
            own["one"]()
        heard.end()
        assert told.started == ["one"] * most


def test_the_things_of_the_project_go_as_without_the_watch(tmp_path: pathlib.Path) -> None:
    """At the end of the process Python takes the modules apart. What is held until after that can
    use nothing of its module any more."""
    (tmp_path / "tables.py").write_text("""
import os

class Last:
    def __del__(self): print("gone", os.getpid() > 0)

last, kept = Last(), {}

def use():
    kept["it"] = last
    return Last
""")
    (tmp_path / "runs.py").write_text("""
import os
import sys

import incremental_watch as watch

sys.path.insert(0, os.getcwd())
watch.install(own=[])
watch.before_stages(os.getcwd(), os.getcwd() + "/scratch")
import tables

for _ in range(2):
    watch.begin(os.getcwd(), os.getcwd() + "/scratch")
    tables.use()
    watch.finish_stage()
""")
    env = {**os.environ, "PYTHONPATH": os.pathsep.join(sys.path)}
    done = subprocess.run(
        [sys.executable, "runs.py"], capture_output=True, text=True, cwd=tmp_path, env=env
    )
    assert (done.returncode, done.stdout, done.stderr) == (0, "gone True\n", "")


@pytest.mark.parametrize("before", ["", "watch.begin(here, here); watch.finish_stage()"])
def test_what_happens_after_the_modules_are_taken_apart_is_no_error(
    before: str, tmp_path: pathlib.Path
) -> None:
    """Of a module that somebody still holds then, Python puts None in the place of each name: first
    of those with a line before them."""
    ends = f"""
import atexit, posix, threading

import incremental_watch as watch
from incremental_watch import _hooks

watch.install(own=[])
lists, names, here = posix.listdir, vars(_hooks), posix.getcwd()
{before}
atexit._run_exitfuncs()
for is_first in (True, False):
    for name in names:
        if name != "__builtins__" and name.startswith("_") is is_first:
            names[name] = None
    lists(".")
    other = threading.Thread(target=lists, args=(".",))
    other.start()
    other.join()
"""
    env = {**os.environ, "PYTHONPATH": os.pathsep.join(sys.path)}
    done = subprocess.run(
        [sys.executable, "-c", ends], capture_output=True, text=True, cwd=tmp_path, env=env
    )
    assert (done.returncode, done.stderr) == (0, "")


# The hook of the watch, which the library calls for some events alone, or Python for each.

HOOK = """
import os, sys, threading
import incremental_watch as watch
from incremental_watch import _hooks

told, hear, refuses = [], _hooks._hear, set()
def stands_in(event, given):
    told.append(event)
    if event in refuses:
        raise PermissionError(event)
    hear(event, given)
_hooks._hear = stands_in
watch.install(own=[], library=sys.argv[1] or None)
told.clear()
def some(): pass
"""


def by_hook(of: str, library: str, where: pathlib.Path) -> str:
    (where / "words.txt").write_text("one")
    asked = [sys.executable, "-c", HOOK + textwrap.dedent(of), library]
    env = {**os.environ, "PYTHONPATH": os.pathsep.join(sys.path)}
    done = subprocess.run(asked, cwd=where, env=env, capture_output=True, text=True, timeout=60)
    assert (done.returncode, done.stderr) == (0, ""), done.stderr
    return done.stdout.rstrip("\n")


by_whom = pytest.mark.parametrize("by_library", [True, False], ids=["by the library", "by Python"])


@by_whom
def test_the_hook_is_called_for_what_it_does_something_for(
    by_library: bool, library: str, tmp_path: pathlib.Path
) -> None:
    """`id` and a look at the code of a function are events too, and most of all that there are."""
    uses = """
    id(some), some.__code__, compile("1", "one", "eval"), sys._getframe(), open("words.txt").close()
    os.mkdir("made"), os.rmdir("made")
    print(*told)
    """
    told = by_hook(uses, library if by_library else "", tmp_path).split()
    others = {"builtins.id", "object.__getattr__", "compile"}
    assert set(told) & others == (set() if by_library else others)
    assert [one for one in told if one not in others and one != "sys._getframe"] == [
        *("open", "os.mkdir", "os.rmdir")
    ]
    assert "sys._getframe" in told


@by_whom
def test_what_the_hook_raises_comes_to_who_asked(
    by_library: bool, library: str, tmp_path: pathlib.Path
) -> None:
    uses = """
    refuses.add("open")
    try:
        open("words.txt")
    except PermissionError as error:
        refuses.clear()
        print(error, open("words.txt").read())
    """
    assert by_hook(uses, library if by_library else "", tmp_path) == "open one"


@by_whom
def test_nobody_traces_the_hook(by_library: bool, library: str, tmp_path: pathlib.Path) -> None:
    """Coverage, a debugger and a profiler see the code of the project alone."""
    uses = """
    seen = []
    def sees(frame, event, given):
        seen.append(frame.f_code.co_filename)
        return sees
    def opens(): open("words.txt").close()
    opens()
    for put in sys.settrace, sys.setprofile:
        put(sees)
        opens()
        put(None)
    print({os.path.basename(one) for one in seen} - {"<string>", "<frozen codecs>"})
    """
    assert by_hook(uses, library if by_library else "", tmp_path) == "set()"


@by_whom
def test_another_interpreter_of_the_process_does_not_call_the_hook(
    by_library: bool, library: str, tmp_path: pathlib.Path
) -> None:
    """It has objects of its own, and the hook is one of the first interpreter."""
    uses = """
    try: import _interpreters as other
    except ImportError: import _xxsubinterpreters as other
    one = other.create()
    (getattr(other, "exec", None) or other.run_string)(one, "for _ in range(1000): open('words.txt').close()")
    other.destroy(one)
    print(told.count("open"), open("words.txt").read())
    """
    assert by_hook(uses, library if by_library else "", tmp_path) == "0 one"


@by_whom
def test_what_is_used_as_python_ends_is_no_crash(
    by_library: bool, library: str, tmp_path: pathlib.Path
) -> None:
    uses = """
    class Late:
        opens = staticmethod(open)
        def __del__(self): self.opens("words.txt").close()
    late, sys.modules["late"] = Late(), Late()
    def goes_on():
        while True: open("words.txt").close()
    threading.Thread(target=goes_on, daemon=True).start()
    print("whole")
    """
    for _ in range(5):
        assert by_hook(uses, library if by_library else "", tmp_path) == "whole"
