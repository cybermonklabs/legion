"""Whether a stage left something in its process that a later one can find.

A module can keep what it read for the first stage, such as a table that is loaded once. So the
objects that modules lead to are compared by their addresses. None of their own code runs for that.
"""

from __future__ import annotations

import collections
import contextvars
import functools
import gc
import genericpath
import linecache
import logging
import os
import re
import sys
import threading
import time
import types
import weakref
import zlib
from collections.abc import Callable, Collection, Iterable, Mapping
from importlib.machinery import ModuleSpec
from typing import Any

from incremental_watch._hooks import IMPORTS, behind
from incremental_watch._places import whole

type _Space = Mapping[Any, Any]
# The address of each name's value, and of what it leads to where that can change in its place.
type _State = tuple[dict[str, int], dict[str, list[int]]]
# Of each call on the way: the names of its module, the line, and the instruction.
type _Place = tuple[tuple[int, int, int], ...]

# From so many objects on, or for so many bytes in one, nobody compares: it counts as changed.
_MOST = 200_000
_MOST_BYTES = 1 << 20
# As `id`, of which Python tells each audit hook.
_address: Callable[[object], int] = object.__hash__
# Of a class, without the code that its own class can put there.
_module_of: Callable[[type], object] = type.__dict__["__module__"].__get__
_names_of: Callable[[type], Mapping[str, Any]] = type.__dict__["__dict__"].__get__
_all_of: Callable[[type], tuple[type, ...]] = type.__dict__["__mro__"].__get__
_names_in: Callable[[types.ModuleType], _Space] = vars(types.ModuleType)["__dict__"].__get__
_CACHED = type(functools.lru_cache(lambda: None))
_KEEP_NOTHING = (
    *(linecache.__file__, IMPORTS, os.path.join(os.path.dirname(__file__), "")),
    *(os.__file__, os.path.__file__, genericpath.__file__),  # but for the variables
)
_LEAVES = {
    *(str, bytes, int, float, bool, type(None), re.Pattern, types.CodeType),
    *(types.BuiltinFunctionType, types.GetSetDescriptorType, types.MemberDescriptorType),
}
_HOST, _LIBRARY, _PROJECT, _OTHER = 1, 2, 3, 4
_NOBODY = frozenset[int]()
_LEADS_ON = 1 << 14  # `Py_TPFLAGS_HAVE_GC`
# By which code gets at something that it does not name.
_BY_ANY_NAME = frozenset(
    "__dict__ __globals__ __import__ __subclasses__ attrgetter eval exec gc getattr getmembers"
    " globals import_module inspect locals methodcaller modules pickle runpy vars".split()
)


class Kept:
    """`is_of_project` says of a source file whether it is the project's own."""

    def __init__(self, is_of_project: Callable[[str], bool]) -> None:
        self._is_of_project = is_of_project
        self._modules: dict[int, _Space] = {}
        self._gone: list[_Space] = []  # that were among them
        self._imported = 0
        self._known = _Known()
        self._before: dict[int, _State] | None = {}  # None where there is too much
        self._reach: _Reach | None = None  # for the modules as they are in `_before`
        # Of each library that looked at something: what it held then, or None while it is imported.
        self._libraries: dict[int, tuple[_Space, _State | None]] = {}
        self._others: dict[int, bool] = {}
        self._askers: dict[str, frozenset[int]] = {}
        # From where in the code each path was asked for; nothing where that is more than one place.
        self._places: dict[str, set[_Place]] = {}
        self._kinds: dict[int, tuple[int, _Space]] = {}
        # Of each module of the project that this stage imported: what it held at the end of that.
        self._new: dict[int, tuple[_Space, _State]] = {}
        self._for_imports: set[str] = set()  # the paths that were looked at for such an import
        self._thread = 0
        self._sent: dict[int, _State] = {}
        self._variables: dict[bytes, bytes] = {}
        self._changed: set[bytes] = set()

    def begin(self) -> None:
        """A stage begins. What was imported since the last one is not of this stage."""
        self._variables = dict(_variables())
        self._sent = _of_sent()
        self._libraries.clear()
        self._others.clear()
        self._askers.clear()
        self._places.clear()
        self._kinds.clear()
        self._new.clear()
        self._for_imports.clear()
        self._thread = threading.get_ident()
        spaces = self._spaces()
        if self._before is not None and not spaces.keys() <= self._before.keys():
            walk = _Walk(self._known)
            for at, space in spaces.items():
                if at not in self._before:
                    self._before[at] = walk.space(space)
            self._reach = None
            self._forget_too_much(walk)

    def pause(self) -> None:
        """The stage is over. The host can change variables from here on."""
        before, now = self._variables, _variables()
        self._changed = {name for name, value in now.items() if before.get(name) != value}

    def asked_by(self, path: str, frame: types.FrameType | None, own: tuple[str, ...]) -> None:
        """A library that looks at a file can keep it too: those on the way to the look count.
        `linecache` does not: who takes a line from there looks first whether the file changed. And
        what the import system gives is in the modules."""
        kinds, askers, way = self._kinds, set[int](), list[types.FrameType]()
        # Who started another thread is not to be seen from there.
        is_for_import = threading.get_ident() != self._thread and self._is_importing()
        while frame is not None:
            space = frame.f_globals
            at = _address(space)
            if at not in kinds:
                kinds[at] = self._kind_of(frame, own), space
            kind = kinds[at][0]
            if kind == _HOST:
                frame = behind(frame)
                continue
            if kind != _OTHER:
                way.append(frame)
            if kind == _LIBRARY:
                askers.add(at)
                if at not in self._libraries:
                    before = None if _is_being_imported(space) else self._state(space)
                    self._libraries[at] = space, before
            is_for_import |= kind == _PROJECT and _is_being_imported(space)
            frame = frame.f_back
        if is_for_import:
            self._for_imports.add(path)
        self._askers[path] = self._askers.get(path, _NOBODY) | askers
        place = tuple((_address(one.f_globals), one.f_lineno or 0, one.f_lasti) for one in way)
        known = self._places.setdefault(path, {place})
        if place not in known:
            if known and _is_one_place(next(iter(known)), place, way):
                known.add(place)
            else:
                known.clear()

    def is_of_one_place(self, path: str) -> bool:
        """Whether one place in the code asked for it each time, as `while not path.exists()`."""
        return bool(self._places.get(path))

    def _kind_of(self, frame: types.FrameType, own: tuple[str, ...]) -> int:
        """Of the module, also for code that it made itself (`<string>`). Python tells each hook
        when somebody takes the code of a frame, so that is asked once for a module."""
        code = frame.f_code.co_filename
        file = code if code.startswith(IMPORTS) else frame.f_globals.get("__file__")
        if not isinstance(file, str):
            file = code
        if file.startswith(own):
            return _HOST
        if file.startswith(_KEEP_NOTHING):
            return _OTHER
        return _PROJECT if self._is_of_project(file) else _LIBRARY

    def _is_importing(self) -> bool:
        return any(map(_is_being_imported, self._spaces().values()))

    def imported(self, name: str) -> None:
        """The import system is done with this module."""
        module: Any = sys.modules.get(name)
        if not issubclass(type(module), types.ModuleType):
            return
        space = _names_in(module)
        if isinstance(file := space.get("__file__"), str) and self._is_of_project(file):
            self._for_imports.add(whole(file))
            walk = _Walk(self._known)
            state = walk.space(space)
            if len(walk.owners) < _MOST:
                self._new[_address(module)] = space, state

    def is_new(self) -> bool:
        """Whether the stage imported a module of the project."""
        return bool(self._new)

    def is_kept(self, path: str) -> bool | None:
        """Whether it was looked at for a module of the project that was imported, or one of the
        libraries that looked at it holds something else now. None where nobody knows who looked,
        as for what C code read."""
        if path in self._for_imports:
            return True
        askers = self._askers.get(path)
        return None if askers is None else any(map(self._is_other, askers))

    def is_library_other(self) -> bool:
        return any(map(self._is_other, self._libraries))

    def _is_other(self, at: int) -> bool:
        if at not in self._others:
            space, before = self._libraries[at]
            self._others[at] = before is None or self._state(space) != before
        return self._others[at]

    def changed(self, variables: Iterable[str] = ()) -> set[str] | None:
        """The names in the project's modules by which code gets something else than when this was
        asked last. None where a later stage can get it by no name: there is too much to compare,
        or one of the `variables` is another one, which the project's own code set in this stage."""
        before = self._before
        if before is None:
            return None
        spaces, walk = self._spaces(), _Walk(self._known)
        # In the order of the last time, since each thing is listed where it is found first.
        now = {at: walk.space(spaces[at]) for at in {**before, **spaces} if at in spaces}
        self._before = now
        # What is gone holds nothing for anybody.
        names = set[str]()
        for at, state in now.items():
            if at not in before and self._is_as_imported(at):
                continue
            names |= _names_of_change(before.get(at, ({}, {})), state)
        if names or before.keys() != now.keys():
            self._reach = None
        self._known.forget(self._gone)
        self._gone = []
        self._forget_too_much(walk)
        if (
            self._before is None
            or not self._changed.isdisjoint(map(os.fsencode, variables))
            or any(self._sent.get(at) != state for at, state in _of_sent().items())
        ):
            return None
        return self._reach_of_now().leads_to(names) if names else names

    def _reach_of_now(self) -> _Reach:
        if self._reach is None:
            spaces = self._spaces()
            self._reach = _Reach(
                self._known, [spaces[at] for at in self._before or () if at in spaces]
            )
        return self._reach

    def reaches(self, ran: Iterable[types.CodeType], names: set[str], own: tuple[str, ...]) -> bool:
        """Whether this code can get what one of these names leads to. That of the host is in the
        directories `own`. A host that only calls C code can have called anything."""
        no_codes = (*own, *_KEEP_NOTHING)
        codes = [code for code in ran if not code.co_filename.startswith(no_codes)]
        if self._before is None or not codes:
            return True
        reach, inner = self._reach_of_now(), set[int]()
        names = reach.leads_to(names)
        left = list(codes)
        while left:
            nested = [one for one in left.pop().co_consts if type(one) is types.CodeType]
            inner.update(map(_address, nested))
            left += nested
        for code in codes:
            functions = reach.functions(code)
            # What a function itself leads to, each name that leads to the function leads to too.
            if any(of <= names for of in functions):
                return True
            is_made = bool(functions) and code.co_filename.startswith("<")  # by `exec`
            if (is_made or self._is_of_project(code.co_filename)) and (
                not names.isdisjoint(code.co_names)
                or not _BY_ANY_NAME.isdisjoint(code.co_names)
                or not (functions or _address(code) in inner)
            ):
                return True
        return False

    def _is_as_imported(self, at: int) -> bool:
        if at not in self._new:
            return False
        space, state = self._new[at]
        return self._state(space) == state

    def _state(self, space: _Space) -> _State:
        """Of one module, for itself."""
        return _Walk(self._known).space(space)

    def _forget_too_much(self, walk: _Walk) -> None:
        if len(walk.owners) >= _MOST:
            self._before = self._reach = None
            self._known = _Known()

    def _spaces(self) -> dict[int, _Space]:
        """The names of the project's modules."""
        if self._imported != len(sys.modules):
            self._imported = len(sys.modules)
            modules = [
                (_address(module), _names_in(module))
                for module in list(sys.modules.values())
                if issubclass(type(module), types.ModuleType)
            ]
            before = self._modules
            self._modules = {
                at: space
                for at, space in modules
                if isinstance(file := space.get("__file__"), str) and self._is_of_project(file)
            }
            self._gone += [space for at, space in before.items() if at not in self._modules]
        return self._modules


def _is_one_place(one: _Place, other: _Place, way: list[types.FrameType]) -> bool:
    """Python has the condition of a `while` twice, for its first turn and for all others. `way` has
    the calls of `other`."""
    if [at[:2] for at in one] != [at[:2] for at in other]:
        return False
    for (*_, first), (*_, second), frame in zip(one, other, way, strict=True):
        if first != second:
            where = list(frame.f_code.co_positions())
            if where[first // 2 :][:1] != [where[second // 2]] or None in where[second // 2]:
                return False
    return True


def _is_being_imported(space: _Space) -> bool:
    spec = space.get("__spec__")
    return type(spec) is ModuleSpec and getattr(spec, "_initializing", False)


def _of_sent() -> dict[int, _State]:
    """The states of the classes that cloudpickle sent without their module. It knows them again,
    and fills them anew each time it takes one out. They must not live longer for this look."""
    pickles = sys.modules.get("cloudpickle.cloudpickle")
    sent: Mapping[Any, Any] = getattr(pickles, "_DYNAMIC_CLASS_TRACKER_BY_ID", {})
    classes = [one for one in list(sent.values()) if isinstance(one, type)]  # or a `TypeVar`
    return {_address(one): _Walk(_Known()).space(_names_of(one)) for one in classes}


def _variables() -> dict[bytes, bytes]:
    return getattr(os.environ, "_data", {})


class _Names:
    """The names of a module or a class with the addresses of their values, and which of these can
    lead to something that changes in its place."""

    def __init__(self, space: _Space, module: object, owner: Callable[[], object]) -> None:
        self.owner, self.values = owner, list(map(_address, space.values()))
        self.at: dict[str, int] = {}
        self.leads: list[str] = []
        self.functions: list[str] = []  # that lead on only by an attribute that somebody sets
        for name, value in _named(space):
            kind = type(value)
            if kind is types.ModuleType:
                continue  # a package gets a name for each of its modules when that is imported
            self.at[name] = _address(value)
            if kind is types.FunctionType and all(type(one) in _LEAVES for one in _of(value)):
                self.functions.append(name)
            elif not _is_end(value, kind, module):
                self.leads.append(name)

    def leading(self, space: _Space) -> list[tuple[str, Any]]:
        set_there = [name for name in self.functions if space[name].__dict__]
        return [(name, space[name]) for name in (*self.leads, *set_there)]


class _Known:
    """The names of modules and classes from one look to the next."""

    def __init__(self) -> None:
        self._all: dict[int, _Names] = {}

    def of_module(self, space: _Space) -> _Names:
        return self._of(_address(space), space, space.get("__name__"), lambda: space)

    def of_class(self, one: type, module: object) -> _Names:
        return self._of(_address(one), _names_of(one), module, weakref.ref(one))

    def _of(self, at: int, space: _Space, module: object, owner: Callable[[], object]) -> _Names:
        names = self._all.get(at)
        is_same = names is not None and names.owner() is owner()
        if names is None or not is_same or names.values != list(map(_address, space.values())):
            names = self._all[at] = _Names(space, module, owner)
        return names

    def forget(self, spaces: Iterable[_Space]) -> None:
        for space in spaces:
            self._all.pop(_address(space), None)
        self._all = {at: one for at, one in self._all.items() if one.owner() is not None}


class _Walk:
    """Goes from a name to all that it leads to, each thing once."""

    def __init__(self, known: _Known) -> None:
        self._known = known
        self.owners: dict[int, str] = {}  # the first name that leads to it

    def space(self, space: _Space) -> _State:
        names, module = self._known.of_module(space), space.get("__name__")
        leading = names.leading(space)
        return names.at, {name: self.follow(name, value, module) for name, value in leading}

    def follow(self, name: str, value: Any, module: object) -> list[int]:
        """The addresses of what it leads to. They have one order as long as nothing changes."""
        found, seen, left = list[int](), self.owners, [value]
        while left and len(seen) < _MOST:
            found += map(_address, left)
            leads_on, more = list[Any](), list[Any]()
            for value in left:
                kind, at = type(value), _address(value)
                self.meets(name, value, at)
                if at in seen or _is_end(value, kind, module):
                    continue
                seen[at] = name
                if kind is types.FunctionType:
                    more += _of(value)
                    more += value.__dict__.values()
                elif issubclass(kind, type):
                    found += self.names_of(value, module, more)
                elif kind is _CACHED:
                    found.append(_CACHED.cache_info(value).misses)
                    more += vars(value).values()
                elif kind is contextvars.ContextVar:
                    more.append(value.get(None))
                elif kind.__flags__ & _LEADS_ON:
                    leads_on.append(value)
                else:
                    found.append(_content(value))
            left = [*gc.get_referents(*leads_on), *more]
            left = [value for value in left if type(value) is not types.ModuleType]
        return found

    def meets(self, name: str, value: Any, at: int) -> None: ...

    def names_of(self, one: type, module: object, more: list[Any]) -> Iterable[int]:
        names = self._known.of_class(one, module)
        more += [value for _, value in names.leading(_names_of(one))]
        return names.at.values()


class _Reach(_Walk):
    """Which name of the project's modules leads to what."""

    def __init__(self, known: _Known, spaces: Iterable[_Space]) -> None:
        super().__init__(known)
        # For each name, what it leads to, as far as another one can be the first there.
        self._others = collections.defaultdict[str, set[int]](set)
        # For each code, the functions that have it, each with the names that lead to it.
        self._codes: dict[int, tuple[types.CodeType, dict[int, set[str]]]] = {}
        for space in spaces:
            for name, value in _named(space):
                if type(value) is not types.ModuleType:
                    self.follow(name, value, space.get("__name__"))

    def meets(self, name: str, value: Any, at: int) -> None:
        kind = type(value)
        if kind is types.FunctionType:
            code = value.__code__
            functions = self._codes.setdefault(_address(code), (code, {}))[1]
            functions.setdefault(at, set()).add(name)
        if kind not in _LEAVES and not issubclass(kind, logging.Filterer):
            self._others[name].add(at)

    def names_of(self, one: type, module: object, more: list[Any]) -> Iterable[int]:
        more += [value for _, value in _named(_names_of(one))]
        more += _all_of(one)
        return ()

    def functions(self, code: types.CodeType) -> Collection[set[str]]:
        return self._codes[_address(code)][1].values() if _address(code) in self._codes else ()

    def leads_to(self, names: set[str]) -> set[str]:
        """These, and each name that leads to what one of these is the first to lead to."""
        found, is_more = set(names), bool(names)
        while is_more:
            more = {
                name
                for name, others in self._others.items()
                if name not in found and any(self.owners.get(one) in found for one in others)
            }
            found |= more
            is_more = bool(more)
        return found


def _is_end(value: Any, kind: type, module: object) -> bool:
    """Whether nothing is behind it that a stage can leave, or something that is looked at where it
    is from."""
    if kind in _LEAVES or issubclass(kind, logging.Filterer):
        return True  # each logger leads to all others, and changes with each message
    if kind is dict:  # the names of a module are followed for that one
        return "__builtins__" in value or "__build_class__" in value
    return issubclass(kind, type) and _module_of(value) != module


def _of(function: types.FunctionType) -> list[Any]:
    """What it leads to, but for its attributes."""
    named = function.__kwdefaults__
    values = named.values() if named else ()
    return [*(function.__defaults__ or ()), *(function.__closure__ or ()), *values]


def _names_of_change(before: _State, now: _State) -> set[str]:
    (was_at, was), (at, found) = before, now
    names = set() if was_at is at else {name for name, one in at.items() if was_at.get(name) != one}
    return names | {name for name, one in found.items() if was.get(name) != one}


def _named(space: _Space) -> list[tuple[str, Any]]:
    names = list(space.items())
    return [(name, value) for name, value in names if not str(name).startswith("__")]


def _content(value: Any) -> int:
    """An array can be filled in its place."""
    try:
        view = memoryview(value)
    except (TypeError, ValueError, BufferError):
        return 0
    return zlib.crc32(view.tobytes()) if view.nbytes < _MOST_BYTES else time.time_ns()
