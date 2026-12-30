"""What the code of a stage can get at in the modules of the project, and what of that it changed.

A module can keep what it read for the first stage, such as a table that is loaded once. Code gets
at such a thing by a name. So as each piece of the project's code runs for the first time in a
stage, what its names lead to is noted, and it is compared when the stage is over, by the addresses.
None of the project's own code runs for that.
"""

from __future__ import annotations

import collections
import contextvars
import functools
import gc
import logging
import re
import sys
import threading
import time
import types
import zlib
from collections.abc import Callable, Iterable, Mapping
from typing import Any

from incremental_watch._hooks import caller

type Space = Mapping[Any, Any]
# A name, in the module at this address.
type _Name = tuple[int, str]

# From so many addresses on, or for so many bytes in one thing, nobody compares: it is too much.
_MOST = 200_000
_MOST_BYTES = 1 << 20
# As `id`, of which Python tells each audit hook.
address: Callable[[object], int] = object.__hash__
# Of a class, without the code that its own class can put there.
_module_of: Callable[[type], object] = type.__dict__["__module__"].__get__
names_of: Callable[[type], Mapping[str, Any]] = type.__dict__["__dict__"].__get__
_all_of: Callable[[type], tuple[type, ...]] = type.__dict__["__mro__"].__get__
names_in: Callable[[types.ModuleType], Space] = vars(types.ModuleType)["__dict__"].__get__
_CACHED = type(functools.lru_cache(lambda: None))
_LEAVES = {
    *(str, bytes, int, float, bool, type(None), re.Pattern, types.CodeType),
    *(types.BuiltinFunctionType, types.GetSetDescriptorType, types.MemberDescriptorType),
}
_MANY = {list, tuple, dict, set, frozenset, collections.deque}
_LEADS_ON = 1 << 14  # `Py_TPFLAGS_HAVE_GC`

# With one of these, code gets at a name that it does not have: in any module, in its own one, and
# in one that it has in its hand.
_IN_ALL = frozenset("__import__ __subclasses__ get_objects import_module modules".split())
_IN_ITS_OWN = frozenset("__dict__ __globals__ f_globals globals vars".split())
_IN_ONE = _IN_ITS_OWN.union(
    "__getattribute__ attrgetter delattr getattr getmembers methodcaller setattr".split()
)
_TOOLS = (3, 4)  # those that Python names for nobody


class TooMuchError(Exception):
    pass


class Things:
    """The names and the things to which somebody can get, as they are now. `is_followed` says of a
    class by its module whether a stage can leave something in it."""

    def __init__(self, is_followed: Callable[[object], bool]) -> None:
        self._is_followed = is_followed
        self.names: dict[_Name, int | None] = {}  # the address of the value, if there is one
        self.holds: dict[int, object] = {}  # what is in each thing that can change in its place
        self.modules: list[types.ModuleType] = []  # by which it came, and which it does not follow
        self._count = 0

    def name(self, space: Space, name: str) -> None:
        value = space.get(name, self)
        self.names[address(space), name] = None if value is self else address(value)
        if value is not self and type(value) not in _LEAVES:
            self.follow([value])

    def all_names(self, space: Space) -> None:
        for name in list(space):
            if not str(name).startswith("__"):
                self.name(space, name)

    def follow(self, left: list[Any]) -> None:
        while left:
            more = list[Any]()
            for value in left:
                kind, at = type(value), address(value)
                if kind in _LEAVES or at in self.holds:
                    continue
                held = self._held_by(value, kind)
                self.holds[at] = tuple(map(address, held)) if type(held) is list else held
                if type(held) is list:
                    more += held
                    self._count += len(held)
            if self._count > _MOST:
                raise TooMuchError
            left = more

    def _held_by(self, value: Any, kind: type) -> list[Any] | object:
        if kind in _MANY and len(value) > _MOST:
            raise TooMuchError
        if kind is types.FunctionType:
            named = value.__kwdefaults__
            own = [*(value.__defaults__ or ()), *(value.__closure__ or ())]
            return [*own, *(named.values() if named else ()), *value.__dict__.values()]
        if issubclass(kind, types.ModuleType):
            self.modules.append(value)
            return None
        if issubclass(kind, logging.Filterer):
            return None  # it leads to all others, and changes with each message
        if kind is dict and ("__builtins__" in value or "__build_class__" in value):
            return None  # the names of a module
        if issubclass(kind, type):
            if not self._is_followed(_module_of(value)):
                return None
            bases = [one for one in _all_of(value) if one is not value]
            named = [(name, one) for name, one in list(names_of(value).items())]
            return [*bases, *(one for name, one in named if not str(name).startswith("__"))]
        if kind is _CACHED:
            return [*vars(value).values(), _CACHED.cache_info(value).misses]
        if kind is contextvars.ContextVar:
            return [value.get(None)]
        return gc.get_referents(value) if kind.__flags__ & _LEADS_ON else _content(value)

    def changed_since(self, before: Things) -> tuple[set[_Name], set[int]]:
        """The names with another value, and the things that hold something else or are new."""
        names = {name for name, at in self.names.items() if before.names.get(name, 0) != at}
        things = {at for at, held in self.holds.items() if before.holds.get(at, self) != held}
        return names, things | {at for name in names if (at := before.names.get(name))}


def _content(value: Any) -> object:
    """An array can be filled in its place."""
    try:
        view = memoryview(value)
    except (TypeError, ValueError, BufferError):
        return None
    return zlib.crc32(view.tobytes()) if view.nbytes < _MOST_BYTES else time.time_ns()


class Reach:
    """What a stage can get at. `modules` gives the names of each module of the project."""

    def __init__(
        self, is_of_project: Callable[[str], bool], modules: Callable[[], Mapping[int, Space]]
    ) -> None:
        self._is_of_project, self._modules = is_of_project, modules
        self._files: dict[str, bool] = {}
        self._known: Mapping[int, Space] = {}  # the modules, and the same by their last names
        self._by_tail: dict[str, list[Space]] = {}
        self._tool: int | None = None
        # What earlier stages changed for those after them.
        self._left_names: set[_Name] = set()
        self._left_things: set[int] = set()
        self._forget()

    def _forget(self) -> None:
        self._is_known = False  # whether it is heard what runs, and some of it was the project's
        self._is_too_much = False
        self._of_project: set[object] = set()  # the modules, by their names
        self._before = self._things()
        self._after: Things | None = None
        self._inner: set[int] = set()  # the code that lies in code that ran
        # In which module it looks for which names; for all that are there where that is None.
        self._names: list[tuple[Space, set[str] | None]] = []
        self._values: list[Any] = []
        self._asked: set[str] = set()

    def _things(self) -> Things:
        return Things(self._of_project.__contains__)

    def begin(self) -> None:
        """A stage begins, and its code is heard from now on."""
        self._forget()
        tools = sys.monitoring
        self._tool = next((one for one in _TOOLS if tools.get_tool(one) is None), None)
        if self._tool is None:
            return
        tools.use_tool_id(self._tool, __name__)
        for event in (tools.events.PY_START, tools.events.PY_RESUME):
            tools.register_callback(self._tool, event, self._starts)
        tools.set_events(self._tool, tools.events.PY_START | tools.events.PY_RESUME)
        tools.restart_events()
        for thread, frame in sys._current_frames().items():
            while thread != threading.get_ident() and frame is not None:
                self._runs(frame.f_code, frame)
                frame = frame.f_back

    def end(self) -> None:
        if self._tool is None:
            return
        tools = sys.monitoring
        tools.set_events(self._tool, 0)
        for event in (tools.events.PY_START, tools.events.PY_RESUME):
            tools.register_callback(self._tool, event, None)
        tools.free_tool_id(self._tool)
        self._tool = None

    def _starts(self, code: types.CodeType, _: int) -> object:
        try:
            self._runs(code, None)
        except Exception:  # it would be one of the project's own code
            self._is_too_much = True
        return sys.monitoring.DISABLE

    def _runs(self, code: types.CodeType, frame: types.FrameType | None) -> None:
        file = code.co_filename
        if (is_own := self._files.get(file)) is None and not file.startswith("<"):
            is_own = self._files[file] = self._is_of_project(file)
        if is_own is False or self._is_too_much:
            return
        frame = frame or caller(2)
        space = frame.f_globals
        if is_own is None:  # code that somebody made of a text, in the module that it is for
            file = space.get("__file__")
            if not isinstance(file, str) or not self._is_of_project(file):
                return
        self._is_known = True
        try:
            self._note(code, frame, space)
        except TooMuchError:
            self._is_too_much = True

    def _note(self, code: types.CodeType, frame: types.FrameType, space: Space) -> None:
        self._of_project.add(space.get("__name__"))
        is_inner = address(code) in self._inner
        self._inner.update(address(one) for one in code.co_consts if type(one) is types.CodeType)
        first, _, is_in_another = code.co_qualname.partition(".")
        asked = {*code.co_names, first}
        self._asked |= asked
        spaces = [space, *self._named_modules(asked)]
        if not _IN_ALL.isdisjoint(asked):
            spaces += self._modules().values()
        # Of a function that another one made, and for which nobody who ran had a name.
        is_strange = bool(code.co_freevars) and not is_inner
        values = [frame.f_locals.get(name) for name in code.co_freevars if is_strange]
        if is_in_another and code.co_argcount:  # a method can be that of another class
            one = frame.f_locals.get(code.co_varnames[0])
            values.append(one if issubclass(type(one), type) else type(one))
        self._values += values
        self._before.follow(values)
        is_all = is_strange or not _IN_ITS_OWN.isdisjoint(asked)
        self._look(spaces, asked, is_all, not _IN_ONE.isdisjoint(asked))

    def _named_modules(self, asked: set[str]) -> list[Space]:
        """Those that an import in the code can give it."""
        if (modules := self._modules()) is not self._known:
            self._known = modules
            self._by_tail = collections.defaultdict[str, list[Space]](list)
            for space in modules.values():
                self._by_tail[_tail(str(space.get("__name__")))].append(space)
        return [space for name in asked for space in self._by_tail.get(_tail(name), ())]

    def _look(
        self, spaces: list[Space], asked: set[str], is_all: bool, is_all_of_one: bool
    ) -> None:
        """Also in each module to which the names lead."""
        done = set[int]()
        while spaces:
            space = spaces.pop(0)
            if address(space) in done:
                continue
            done.add(address(space))
            names = None if (is_all if len(done) == 1 else is_all_of_one) else asked
            self._names.append((space, names))
            _get(self._before, space, names)
            for module in self._before.modules:
                file = names_in(module).get("__file__")
                if isinstance(file, str) and self._is_of_project(file):
                    self._of_project.add(names_in(module).get("__name__"))
                    spaces.append(names_in(module))
            self._before.modules.clear()

    def imported(self, space: Space) -> None:
        """The stage imported this module of the project. What the import put there is no change."""
        self._of_project.add(space.get("__name__"))
        for name in [name for name in self._before.names if name[0] == address(space)]:
            del self._before.names[name]
        is_all = any(one is space and names is None for one, names in self._names)
        self._names.append((space, None if is_all else set(self._asked)))
        try:
            _get(self._before, space, self._names[-1][1])
        except TooMuchError:
            self._is_too_much = True

    def _is_unknown(self) -> bool:
        if not self._is_known or self._is_too_much:
            return True
        if self._after is None:
            after = self._after = self._things()
            try:
                after.follow(self._values)
                for space, names in self._names:
                    _get(after, space, names)
            except TooMuchError:
                self._is_too_much = True
            self._values.clear()
        return self._is_too_much

    def forget(self) -> None:
        """The stage is over, and what it had in its hands can go."""
        self._forget()

    def has_left(self) -> bool:
        return bool(self._left_names or self._left_things)

    def takes(self) -> bool:
        """Whether the stage could get at what an earlier one changed."""
        if not self.has_left():
            return False
        if self._is_unknown() or self._after is None:
            return True
        return any(
            not self._left_names.isdisjoint(one.names)
            or not self._left_things.isdisjoint(one.holds)
            for one in (self._before, self._after)
        )

    def leaves(self) -> bool | None:
        """Whether the stage changed something for those after it. None where nobody knows what."""
        if self._is_unknown() or self._after is None:
            return None
        names, things = self._after.changed_since(self._before)
        self._left_names |= names
        self._left_things |= things
        return bool(names or things)

    def is_left_to_all(self) -> None:
        self._left_names.clear()
        self._left_things.clear()


def _tail(name: str) -> str:
    return name.rpartition(".")[2]


def _get(things: Things, space: Space, names: Iterable[str] | None) -> None:
    if names is None:
        things.all_names(space)
        return
    for name in names:
        things.name(space, name)


def state(spaces: Iterable[Space], module: object) -> object:
    """All that these names lead to, to be compared with a later state. Only classes of this module
    are followed."""
    things = Things(lambda name: name == module)
    try:
        for space in spaces:
            things.all_names(space)
    except TooMuchError:
        return time.time_ns()
    return things.names, things.holds
