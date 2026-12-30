"""Whether a stage left something in its process that a later one can find.

A module can keep what it read for the first stage, such as a table that is loaded once. So the
objects that modules lead to are compared by their addresses. None of their own code runs for that.
"""

from __future__ import annotations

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
import zlib
from collections.abc import Callable, Iterable, Mapping
from importlib.machinery import ModuleSpec
from typing import Any

from incremental_watch._hooks import IMPORTS, behind
from incremental_watch._places import whole

type _Space = Mapping[Any, Any]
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


class Kept:
    """`is_of_project` says of a source file whether it is the project's own."""

    def __init__(self, is_of_project: Callable[[str], bool]) -> None:
        self._is_of_project = is_of_project
        self._modules: dict[int, _Space] = {}
        self._imported = 0
        self._before: dict[int, list[int]] | None = {}
        self._seen = set[int]()
        # Of each library that looked at something: what it held then, or None while it is imported.
        self._libraries: dict[int, tuple[_Space, list[int] | None]] = {}
        self._others: dict[int, bool] = {}
        self._askers: dict[str, frozenset[int]] = {}
        # From where in the code each path was asked for; nothing where that is more than one place.
        self._places: dict[str, set[_Place]] = {}
        self._kinds: dict[int, tuple[int, _Space]] = {}
        # Of each module of the project that this stage imported: what it held at the end of that.
        self._new: dict[int, tuple[_Space, list[int]]] = {}
        self._for_imports: set[str] = set()  # the paths that were looked at for such an import
        self._thread = 0
        self._sent: dict[int, list[int]] = {}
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
            new = {at: space for at, space in spaces.items() if at not in self._before}
            self._before |= self._states(new)
            self._forget_too_much()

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
                    before = None if _is_being_imported(space) else _state(space, set())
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
            seen = set[int]()
            state = _state(space, seen)
            if len(seen) < _MOST:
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
            self._others[at] = before is None or _state(space, set()) != before
        return self._others[at]

    def is_something(self, variables: Iterable[str] = ()) -> bool:
        """Whether a module holds something else than when this was asked last, or one of the
        `variables`, which the project's own code set in this stage."""
        before = self._before
        if before is None:
            return True
        spaces, self._seen = self._spaces(), set()
        # In the order of the last time, since each thing is listed where it is found first.
        now = self._states({at: spaces[at] for at in {**before, **spaces} if at in spaces})
        self._before = now
        # What is gone holds nothing for anybody.
        is_changed = any(
            before.get(at) != state and not (at not in before and self._is_as_imported(at))
            for at, state in now.items()
        )
        self._forget_too_much()
        return (
            is_changed
            or not self._changed.isdisjoint(map(os.fsencode, variables))
            or any(self._sent.get(at) != state for at, state in _of_sent().items())
        )

    def _is_as_imported(self, at: int) -> bool:
        if at not in self._new:
            return False
        space, state = self._new[at]
        return _state(space, set()) == state

    def _states(self, spaces: Mapping[int, _Space]) -> dict[int, list[int]]:
        return {at: _state(space, self._seen) for at, space in spaces.items()}

    def _forget_too_much(self) -> None:
        if len(self._seen) >= _MOST:
            self._before = None
            self._seen.clear()

    def _spaces(self) -> dict[int, _Space]:
        """The names of the project's modules."""
        if self._imported != len(sys.modules):
            self._imported = len(sys.modules)
            modules = [
                (_address(module), _names_in(module))
                for module in list(sys.modules.values())
                if issubclass(type(module), types.ModuleType)
            ]
            self._modules = {
                at: space
                for at, space in modules
                if isinstance(file := space.get("__file__"), str) and self._is_of_project(file)
            }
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


def _of_sent() -> dict[int, list[int]]:
    """The states of the classes that cloudpickle sent without their module. It knows them again,
    and fills them anew each time it takes one out. They must not live longer for this look."""
    pickles = sys.modules.get("cloudpickle.cloudpickle")
    sent: Mapping[Any, Any] = getattr(pickles, "_DYNAMIC_CLASS_TRACKER_BY_ID", {})
    classes = [one for one in list(sent.values()) if isinstance(one, type)]  # or a `TypeVar`
    return {_address(one): _state(_names_of(one), set()) for one in classes}


def _variables() -> dict[bytes, bytes]:
    return getattr(os.environ, "_data", {})


def _state(space: _Space, seen: set[int]) -> list[int]:
    """The addresses of all that it leads to and that is not in `seen` yet. They have one order as
    long as nothing changes."""
    module = space.get("__name__")
    found = list[int]()
    left = _named(space)
    while left and len(seen) < _MOST:
        # A package gets a name for each of its modules when that is imported.
        left = [value for value in left if type(value) is not types.ModuleType]
        found += map(_address, left)
        leads_on, more = list[Any](), list[Any]()
        for value in left:
            kind = type(value)
            if kind in _LEAVES or _address(value) in seen:
                continue
            if issubclass(kind, type) and _module_of(value) != module:
                continue  # it is followed where it is from
            seen.add(_address(value))
            if issubclass(kind, type):
                more += _named(_names_of(value))
            elif kind is dict and ("__builtins__" in value or "__build_class__" in value):
                pass  # the names of a module, to which each of its functions leads
            elif issubclass(kind, logging.Filterer):
                pass  # it leads to all others, and changes with each message
            elif kind is _CACHED:
                found.append(_CACHED.cache_info(value).misses)
            elif kind is contextvars.ContextVar:
                more.append(value.get(None))
            elif kind.__flags__ & _LEADS_ON:
                leads_on.append(value)
            else:
                found.append(_content(value))
        left = [*gc.get_referents(*leads_on), *more]
    return found


def _named(space: _Space) -> list[Any]:
    names = list(space.items())
    return [value for name, value in names if not (isinstance(name, str) and name[:2] == "__")]


def _content(value: Any) -> int:
    """An array can be filled in its place."""
    try:
        view = memoryview(value)
    except (TypeError, ValueError, BufferError):
        return 0
    return zlib.crc32(view.tobytes()) if view.nbytes < _MOST_BYTES else time.time_ns()
