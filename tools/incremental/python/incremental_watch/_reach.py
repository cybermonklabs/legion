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
import importlib.machinery
import inspect
import itertools
import logging
import operator
import re
import sys
import threading
import time
import types
import weakref
import zlib
from collections.abc import Callable, Mapping
from typing import Any

from incremental_watch._assigns import Target, targets
from incremental_watch._hooks import caller

type Space = Mapping[Any, Any]
# A name, in the module at this address.
type _Name = tuple[int, str]

# From so many things on nobody compares, nor what is in arrays of more bytes than these in all.
_MOST = 200_000
_MOST_BYTES = 1 << 26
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
_IN_ALL = frozenset(
    "__import__ __subclasses__ get_objects getmodule import_module locate modules resolve_name".split()
)
_IN_ITS_OWN = frozenset("__dict__ __globals__ eval exec f_globals globals vars".split())
_IN_ONE = _IN_ITS_OWN.union(
    "__getattribute__ attrgetter delattr getattr getmembers methodcaller setattr".split()
)
_TOOLS = (3, 4)  # those that Python names for nobody
_EVENTS = (
    sys.monitoring.events.PY_START,
    sys.monitoring.events.PY_RESUME,
    sys.monitoring.events.PY_THROW,
)
_LINE = sys.monitoring.events.LINE
# An assignment to `self.x` can be to another object each time. So often a line is heard for that.
_MOST_TIMES = 10
_MOST_CODE = 20_000  # for which it is kept what is assigned where
_C_CODE = tuple(importlib.machinery.EXTENSION_SUFFIXES)


class TooMuchError(Exception):
    pass


class Things:
    """The names and the things to which somebody can get, as they are now. `is_followed` says of a
    class by its module whether a stage can leave something in it."""

    def __init__(self, is_followed: Callable[[object], bool]) -> None:
        self._is_followed = is_followed
        self.names: dict[_Name, int | None] = {}  # the address of the value, if there is one
        self.holds: dict[int, object] = {}  # what is in each thing that can change in its place
        self.modules: list[types.ModuleType] = []  # those in things; nobody follows them here
        self.cached: dict[int, int] = {}  # of each function that keeps its answers: its code
        self._pinned: list[object] = []  # while it is here, nothing else gets its address
        self._count = self._size = 0

    def name(self, space: Space, name: str) -> None:
        if (key := (address(space), name)) in self.names:
            return
        value = space.get(name, self)
        self.names[key] = None if value is self else address(value)
        if value is not self and not issubclass(type(value), types.ModuleType):
            self.follow([value])

    def follow(self, left: list[Any]) -> None:
        while left:
            more = list[Any]()
            for value in left:
                kind, at = type(value), address(value)
                if at in self.holds:
                    continue
                if kind in _LEAVES:
                    self._pin(value, len(value) if kind is str or kind is bytes else 0)
                    continue
                held = self._held_by(value, kind)
                self.holds[at] = (self._content(value, kind), *map(address, held))
                more += held
                self._count += len(held)
            if self._count > _MOST:
                raise TooMuchError
            left = more

    def _pin(self, value: Any, size: int = 0) -> None:
        if self._size + size > _MOST_BYTES:
            self.holds[address(value)] = hash(value)
        else:
            self._size += size
            self._pinned.append(value)

    def _held_by(self, value: Any, kind: type) -> list[Any]:
        if kind in _MANY and len(value) > _MOST:
            raise TooMuchError
        if kind is types.FunctionType:
            named = value.__kwdefaults__
            own = [*(value.__defaults__ or ()), *(value.__closure__ or ())]
            return [*own, *(named.values() if named else ()), *value.__dict__.values()]
        if issubclass(kind, types.ModuleType):
            self.modules.append(value)
            return []
        if issubclass(kind, logging.Filterer):
            return []  # it leads to all others, and changes with each message
        if kind is dict and ("__builtins__" in value or "__build_class__" in value):
            return []  # the names of a module
        if issubclass(kind, type):
            if not self._is_followed(_module_of(value)):
                return []
            bases = [one for one in _all_of(value) if one is not value]
            named = [(name, one) for name, one in list(names_of(value).items())]
            return [*bases, *(one for name, one in named if not str(name).startswith("__"))]
        if kind is _CACHED:
            code = getattr(vars(value).get("__wrapped__"), "__code__", None)
            self.cached[address(value)] = address(code)
            return list(vars(value).values())
        if kind is contextvars.ContextVar:
            return [value.get(None)]
        if issubclass(kind, weakref.ref):
            return [weakref.ref.__call__(value)]
        if kind.__flags__ & _LEADS_ON:
            return gc.get_referents(value)
        base = _of_kind(kind, "base")  # the array of which another one shows a part
        return [base.__get__(value)] if type(base) is types.GetSetDescriptorType else []

    def _content(self, value: Any, kind: type) -> object:
        if kind is _CACHED:
            return _CACHED.cache_info(value).misses
        if type(_of_kind(kind, "__buffer__")) is not types.WrapperDescriptorType:
            if not kind.__flags__ & _LEADS_ON:
                self._pin(value)
            return None
        try:
            view = memoryview(value)
        except (TypeError, ValueError, BufferError):
            return None
        self._size += view.nbytes
        if self._size > _MOST_BYTES:
            return time.time_ns()
        try:
            return zlib.crc32(view if view.c_contiguous else view.tobytes())
        except NotImplementedError:  # an array of objects
            return zlib.crc32(value.tobytes())

    def changed_since(self, before: Things) -> tuple[set[_Name], set[int]]:
        """The names with another value, and the things that hold something else. What is new is
        in one of those."""
        names = {name for name, at in self.names.items() if before.names.get(name, 0) != at}
        return names, {at for at, held in self.holds.items() if before.holds.get(at, held) != held}


def _of_kind(kind: type, name: str) -> Any:
    return next((names_of(one)[name] for one in _all_of(kind) if name in names_of(one)), None)


class Reach:
    """What a stage can get at. `modules` gives the names of each module of the project."""

    def __init__(
        self, is_of_project: Callable[[str], bool], modules: Callable[[], Mapping[int, Space]]
    ) -> None:
        self._is_of_project, self._modules = is_of_project, modules
        self._files: dict[str, bool] = {}
        self._found: object = None  # what `modules` gave
        self._known: dict[int, Space] = {}  # the same, by the addresses of the names
        self._by_tail: dict[str, list[Space]] = {}  # and by the last part of their names
        self._not_heard: list[Space] = []  # and those of them that are C code
        self._tool: int | None = None
        # Of each code by its address, with the code itself, so that it stays there.
        self._targets: dict[int, tuple[types.CodeType, dict[int, list[Target]]]] = {}
        # What earlier stages changed for those after them.
        self._left_names: set[_Name] = set()
        self._left_things: set[int] = set()
        self._forget()

    def _forget(self) -> None:
        self._is_known = False  # whether it is heard what runs, and some of it was the project's
        self._is_too_much = False
        self._of_project: set[object] = set()  # the modules, by their names
        self._found = None
        self._before = self._things()
        self._after: Things | None = None
        self._ran: set[int] = set()  # the code that ran
        self._inner: set[int] = set()  # and the code that lies in it
        # In which module it looks for which names; for all that are there where that is None.
        self._names: dict[int, tuple[Space, set[str] | None]] = {}
        self._in_things: dict[int, Space] = {}  # the modules to which things lead
        self._values: list[Any] = []
        self._assigning: list[types.CodeType] = []  # code in which a line can assign something
        self._times = collections.Counter[tuple[int, int]]()
        self._assigned_names: set[tuple[int, str | None]] = set()  # None is each name there
        self._assigned_things: set[int] = set()
        self._asked: set[str] = set()
        self._known_at_import: dict[int, int] = {}  # of each new module: how many things were
        self._imports: list[Things] = []  # and what was there after that, so that it is pinned

    def _things(self) -> Things:
        return Things(self._of_project.__contains__)

    def begin(self) -> None:
        """A stage begins, and its code is heard from now on."""
        self._forget()
        if len(self._targets) > _MOST_CODE:
            self._targets.clear()
        tools = sys.monitoring
        self._tool = next((one for one in _TOOLS if tools.get_tool(one) is None), None)
        if self._tool is None:
            return
        tools.use_tool_id(self._tool, __name__)
        for event in _EVENTS:
            tools.register_callback(self._tool, event, self._starts)
        tools.register_callback(self._tool, _LINE, self._comes_to)
        tools.set_events(self._tool, functools.reduce(operator.or_, _EVENTS))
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
        for event in (*_EVENTS, _LINE):
            tools.register_callback(self._tool, event, None)
        for code in self._assigning:
            tools.set_local_events(self._tool, code, 0)
        tools.free_tool_id(self._tool)
        self._tool = None

    def _starts(self, code: types.CodeType, _: int, thrown: BaseException | None = None) -> object:
        try:
            if address(code) not in self._ran:
                self._runs(code, None)
        except Exception:  # it would be one of the project's own code
            self._is_too_much = True
        return sys.monitoring.DISABLE if thrown is None else None

    def _runs(self, code: types.CodeType, frame: types.FrameType | None) -> None:
        file = code.co_filename
        if (is_own := self._files.get(file)) is None and not file.startswith("<"):
            is_own = self._files[file] = self._is_of_project(file)
        if is_own is False or self._is_too_much or file.startswith("<frozen "):
            return
        frame = frame or caller(2)
        space = frame.f_globals
        if is_own is None:  # code that somebody made of a text, in the module that it is for
            file = space.get("__file__")
            is_own = isinstance(file, str) and self._is_of_project(file)
            if file is not None and not is_own:
                return
            is_own |= space.get("__name__") == "__main__"  # `python -c`
        self._is_known |= is_own
        try:
            self._note(code, frame, space)
        except TooMuchError:
            self._is_too_much = True

    def _note(self, code: types.CodeType, frame: types.FrameType, space: Space) -> None:
        self._find_modules()
        self._of_project.add(space.get("__name__"))
        self._ran.add(address(code))
        is_inner = address(code) in self._inner
        self._inner.update(address(one) for one in code.co_consts if type(one) is types.CodeType)
        first, _, is_in_another = code.co_qualname.partition(".")
        asked = {*code.co_names, first}
        self._asked |= asked
        if code.co_name == "<module>":
            self._known_at_import[address(space)] = len(self._before.holds)
        # Of a function that another one made, and for which nobody who ran had a name.
        is_strange = bool(code.co_freevars) and not is_inner
        values = [frame.f_locals.get(name) for name in code.co_freevars if is_strange]
        if is_in_another and code.co_argcount:  # a method can be that of another class
            one = frame.f_locals.get(code.co_varnames[0])
            values.append(one if issubclass(type(one), type) else type(one))
        self._values += values
        self._follow(values)
        is_all_of_one = not _IN_ONE.isdisjoint(asked)
        others = [one for name in asked for one in self._by_tail.get(_tail(name), ())]
        if not _IN_ALL.isdisjoint(asked):
            others += self._known.values()
        self._look(
            [
                *((one, True) for one in self._not_heard),
                *((one, is_all_of_one) for one in others),
                (space, is_strange or not _IN_ITS_OWN.isdisjoint(asked)),
            ],
            asked,
            is_all_of_one=is_all_of_one,
        )

        if address(code) not in self._targets:
            self._targets[address(code)] = code, targets(code)
        if self._targets[address(code)][1] and self._tool is not None:
            self._assigning.append(code)
            sys.monitoring.set_local_events(self._tool, code, _LINE)

    def _comes_to(self, code: types.CodeType, line: int) -> object:
        """It is heard before the line runs, and so also if that fails."""
        try:
            self._times[address(code), line] += 1
            _, by_line = self._targets[address(code)]
            is_same = [self._assigns(one, caller(1)) for one in by_line.get(line, ())]
            is_enough = all(is_same) or self._times[address(code), line] >= _MOST_TIMES
        except Exception:
            self._is_too_much = True
            return sys.monitoring.DISABLE
        return sys.monitoring.DISABLE if is_enough else None

    def _assigns(self, target: Target, frame: types.FrameType) -> bool:
        """Whether the same is assigned each time."""
        space = frame.f_globals
        if target.root is None:
            if frame.f_code.co_flags & inspect.CO_NEWLOCALS or frame.f_locals is space:
                self._assigned_names.add((address(space), target.name))
            return True
        value = (frame.f_locals if target.is_local else space).get(target.root)
        for name in target.path:
            if (inner := _attribute(value, name)) is None:
                break
            value = inner
        if issubclass(type(value), types.ModuleType):
            self._assigned_names.add((address(names_in(value)), target.name))
        elif type(value) is types.FunctionType:  # to what it gives, and that it names
            named = map(value.__globals__.get, value.__code__.co_names)
            self._assigned_things.update(map(address, named))
        else:
            self._assigned_things.add(address(value))
        return not target.is_local

    def _find_modules(self) -> None:
        if (found := self._modules()) is self._found:
            return
        self._found, self._not_heard = found, []
        self._known = {address(space): space for space in found.values()}
        self._by_tail = collections.defaultdict(list)
        for space in found.values():
            self._of_project.add(space.get("__name__"))
            self._by_tail[_tail(str(space.get("__name__")))].append(space)
            if str(space.get("__file__")).endswith(_C_CODE):
                self._not_heard.append(space)

    def _look(
        self, left: list[tuple[Space, bool]], asked: set[str], *, is_all_of_one: bool
    ) -> None:
        """Whether all counts that is there, of each. Also in each module to which a name leads."""
        done = dict[int, bool]()
        while left or self._in_things.keys() - done.keys():
            left = left or [
                (one, is_all_of_one) for at, one in self._in_things.items() if at not in done
            ]
            space, is_all = left.pop()
            at = address(space)
            if at in done and (done[at] or not is_all):
                continue
            done[at] = is_all
            names = {name for name in space if type(name) is str} if is_all else asked
            for name in names:
                if issubclass(type(value := space.get(name)), types.ModuleType) and (
                    address(names_in(value)) in self._known
                ):
                    left.append((names_in(value), is_all_of_one))
            self._get(space, None if is_all else asked)

    def _get(self, space: Space, names: set[str] | None) -> None:
        _, known = self._names.get(address(space), (space, set[str]()))
        if known is None:
            return
        self._names[address(space)] = (space, None if names is None else known | names)
        for name in _all_in(space) if names is None else names - known:
            self._before.name(space, name)
        self._follow([])

    def _follow(self, values: list[Any]) -> None:
        self._before.follow(values)
        for module in self._before.modules:
            if (at := address(names_in(module))) in self._known:
                self._in_things[at] = names_in(module)
        self._before.modules.clear()

    def imported(self, space: Space) -> None:
        """The stage imported this module of the project. What the import put there is no change."""
        self._find_modules()
        for name in [name for name in self._before.names if name[0] == address(space)]:
            del self._before.names[name]
        self._assigned_names = {one for one in self._assigned_names if one[0] != address(space)}
        _, names = self._names.get(address(space), (space, set[str]()))
        names = None if names is None else names | self._asked
        self._names[address(space)] = (space, names)
        now = self._things()
        try:
            for name in _all_in(space) if names is None else names:
                now.name(space, name)
        except TooMuchError:
            self._is_too_much = True
        self._before.names.update(now.names)
        noted, known = self._before.holds, self._known_at_import.get(address(space), 0)
        for at in [at for at in itertools.islice(noted, known, None) if at in now.holds]:
            del noted[at]
            self._assigned_things.discard(at)
        for at, held in now.holds.items():
            noted.setdefault(at, held)
        self._imports.append(now)

    def _is_unknown(self) -> bool:
        if not self._is_known or self._is_too_much:
            return True
        if self._after is None:
            after = self._after = self._things()
            try:
                after.follow(self._values)
                for space, names in self._names.values():
                    for name in _all_in(space) if names is None else names:
                        after.name(space, name)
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
        noted = {name for name in self._assigned_names if name[1] is not None}
        whole = {at for at, name in self._assigned_names if name is None}
        names |= {name for name in {*self._before.names, *self._after.names} if name[0] in whole}
        names |= {(at, name) for at, name in noted if name is not None}
        things |= self._assigned_things & self._before.holds.keys()
        # Such a function counts its call before its code runs, so before anybody looks at it.
        things |= {at for at, code in self._after.cached.items() if code in self._ran}
        self._left_names |= names
        self._left_things |= things
        return bool(names or things)

    def is_left_to_all(self) -> None:
        self._left_names.clear()
        self._left_things.clear()


def _tail(name: str) -> str:
    return name.rpartition(".")[2]


def _attribute(value: Any, name: str) -> Any:
    """None where it is one that code of the class gives."""
    if issubclass(type(value), types.ModuleType):
        return names_in(value).get(name)
    found = inspect.getattr_static(value, name, None)
    if type(found) is types.MemberDescriptorType:
        return found.__get__(value)
    return None if type(found) is property else found


def _all_in(space: Space) -> list[str]:
    return [name for name in list(space) if not str(name).startswith("__")]


def state(space: Space) -> object:
    """All that the names of one module or class lead to, to be compared with a later state. Of the
    classes only its own ones are followed."""
    things = Things(lambda module: module == space.get("__module__", space.get("__name__")))
    try:
        for name in _all_in(space):
            things.name(space, name)
    except TooMuchError:
        return time.time_ns()
    return {name: at for (_, name), at in things.names.items()}, things.holds
