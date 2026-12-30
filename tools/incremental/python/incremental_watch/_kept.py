"""Whether a stage left something in its process that a later one can find.

A module of the project can keep what it read, which is in `_reach`, and so can a library. A stage
can leave a variable too, or a class that came without its module.
"""

from __future__ import annotations

import genericpath
import linecache
import os
import sys
import threading
import types
from collections.abc import Callable, Iterable, Mapping
from importlib.machinery import ModuleSpec
from typing import Any

from incremental_watch._hooks import IMPORTS, behind
from incremental_watch._places import whole
from incremental_watch._reach import Reach
from incremental_watch._things import Space, address, names_in, names_of, state

# Of each call on the way: the names of its module, the line, and the instruction.
type _Place = tuple[tuple[int, int, int], ...]

_KEEP_NOTHING = (
    *(linecache.__file__, IMPORTS, os.path.join(os.path.dirname(__file__), "")),
    *(os.__file__, os.path.__file__, genericpath.__file__),  # but for the variables
)
_HOST, _LIBRARY, _PROJECT, _OTHER = 1, 2, 3, 4
_NOBODY = frozenset[int]()


class Kept:
    """`is_of_project` says of a source file whether it is the project's own."""

    def __init__(self, is_of_project: Callable[[str], bool]) -> None:
        self._is_of_project = is_of_project
        self._modules: dict[int, Space] = {}
        self._imported = self._in_place = 0
        self._reach = Reach(self._is_heard_of, self._spaces)
        # Of each library that looked at something: what it held then, or None while it is imported.
        self._libraries: dict[int, tuple[Space, object]] = {}
        self._others: dict[int, bool] = {}
        self._askers: dict[str, frozenset[int]] = {}
        # From where in the code each path was asked for; nothing where that is more than one place.
        self._places: dict[str, set[_Place]] = {}
        self._kinds: dict[int, tuple[int, Space]] = {}
        self._has_imported = False  # a module of the project
        self._for_imports: set[str] = set()  # the paths that were looked at for that
        self._thread = 0
        self._sent: dict[int, object] = {}
        self._variables: dict[bytes, bytes] = {}
        self._changed: set[bytes] = set()

    def begin(self) -> None:
        """A stage begins."""
        self._variables = dict(_variables())
        self._sent = _of_sent()
        self._libraries.clear()
        self._others.clear()
        self._askers.clear()
        self._places.clear()
        self._kinds.clear()
        self._has_imported = False
        self._for_imports.clear()
        self._thread = threading.get_ident()

    def hears(self, *, is_between: bool = False) -> None:
        """The stage's own code runs from now on. Between two stages it can be that of a module
        which is imported for the next one, or none at all."""
        self._reach.begin(is_between=is_between)

    def is_in_a_fork(self) -> None:
        """What is changed here is not what the stage's own process has."""
        self._reach.end()

    def pause(self) -> None:
        """The stage is over. The host can change variables from here on."""
        self._reach.end()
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
            at = address(space)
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
                    before = None if _is_being_imported(space) else state(space)
                    self._libraries[at] = space, before
            is_for_import |= kind == _PROJECT and _is_being_imported(space)
            frame = frame.f_back
        if is_for_import:
            self._for_imports.add(path)
        self._askers[path] = self._askers.get(path, _NOBODY) | askers
        place = tuple((address(one.f_globals), one.f_lineno or 0, one.f_lasti) for one in way)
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

    def imported(self, name: str, *, is_between: bool = False) -> None:
        """The import system is done with this module. What is held between two stages is none's."""
        module: Any = sys.modules.get(name)
        if not issubclass(type(module), types.ModuleType):
            return
        space = names_in(module)
        if isinstance(file := space.get("__file__"), str) and self._is_of_project(file):
            if not is_between:
                self._for_imports.add(whole(file))
                self._has_imported = True
            self._reach.imported(space)

    def is_new(self) -> bool:
        """Whether the stage imported a module of the project."""
        return self._has_imported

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
            self._others[at] = before is None or state(space) != before
        return self._others[at]

    def has_left(self) -> bool:
        return self._reach.has_left()

    def takes(self) -> bool:
        """Whether the stage could get at something that an earlier one left by a name."""
        return self._reach.takes()

    def leaves(self, variables: Iterable[str]) -> bool | None:
        """Whether the stage left something that a later one gets by a name. None where that can be
        without one, as for the `variables` that the project's own code set."""
        is_by_name = self._reach.leaves()
        # A class that is gone holds nothing for anybody.
        is_in_sent = any(self._sent.get(at) != state for at, state in _of_sent().items())
        is_in_variable = not self._changed.isdisjoint(map(os.fsencode, variables))
        return None if is_in_sent or is_in_variable else is_by_name

    def is_left_to_all(self) -> None:
        """What was left by a name so far, each later stage takes from now on."""
        self._reach.is_left_to_all()

    def is_over(self) -> None:
        self._reach.forget()

    def _is_heard_of(self, file: str) -> bool:
        return self._is_of_project(file) and not file.startswith(_KEEP_NOTHING)

    def _spaces(self, *, is_sure: bool = False) -> dict[int, Space]:
        """The names of the project's modules. Where it `is_sure`, also if somebody put a module
        into the place of another one, for which each has to be looked at."""
        is_same = self._imported == len(sys.modules)
        if is_sure:
            now = hash(tuple(map(address, list(sys.modules.values()))))
            is_same, self._in_place = is_same and self._in_place == now, now
        if not is_same:
            self._imported = len(sys.modules)
            modules = [
                (address(module), names_in(module))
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


def _is_being_imported(space: Space) -> bool:
    spec = space.get("__spec__")
    return type(spec) is ModuleSpec and getattr(spec, "_initializing", False)


def _of_sent() -> dict[int, object]:
    """The states of the classes that cloudpickle sent without their module. It knows them again,
    and fills them anew each time it takes one out. They must not live longer for this look."""
    pickles = sys.modules.get("cloudpickle.cloudpickle")
    sent: Mapping[Any, Any] = getattr(pickles, "_DYNAMIC_CLASS_TRACKER_BY_ID", {})
    classes = [one for one in list(sent.values()) if isinstance(one, type)]  # or a `TypeVar`
    return {address(one): state(names_of(one)) for one in classes}


def _variables() -> dict[bytes, bytes]:
    return getattr(os.environ, "_data", {})
