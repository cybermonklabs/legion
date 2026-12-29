"""What the load of a project read.

The code of a project can read a file that one of its own stages makes. If a stage of the same run
makes it anew, the stages that got the loaded value had the old one. So the engine compares each of
these files when the stage that makes it ends, and the host loads the project again.

Python keeps a library that it imported. One that read a file when it was imported does not read it
again in the second load, and still has the old value: `kept_by_a_library` finds that.
"""

from __future__ import annotations

import contextlib
import ctypes
import functools
import importlib.machinery
import os
import posix
import sys
import time
from collections.abc import Collection
from typing import Any

import incremental_watch._hooks as _hooks
import incremental_watch._library as _library
from incremental_watch._places import STANDARD_LIBRARY, names_of_modules, normal, there

_INSTALLED = f"{os.sep}site-packages{os.sep}"
_HERE = os.path.join(os.path.dirname(__file__), "")

type _Stamp = tuple[int | str | None, ...] | None  # None where nothing is there
type _Read = tuple[str, str, tuple[str, ...]]  # as in `_Load.uses`, and the libraries that asked


class _Load:
    """The listener while the load goes on. It hears the imports and the host's own looks too."""

    hears_all = True

    def __init__(self, root: str, until: str, own: tuple[str, ...]) -> None:
        self.under = os.path.join(root, "")
        self.uses: dict[str, dict[str, None]] = {"file": {}, "dir": {}, "link": {}}
        self.by_libraries: dict[_Read, _Stamp] = {}
        self.before: dict[_Read, _Stamp] = {}
        self.since = time.monotonic_ns(), time.time_ns()
        self.scratch: str | None = None
        self.notes: str | None = None
        self._until = until
        self._own = own
        self._libraries: dict[str, bool] = {}

    def note(self, kind: str, path: str, *, is_python: bool = True) -> None:
        # No stage makes a library, where they lie below the root.
        if not (path + "/").startswith(self.under) or _INSTALLED in path:
            return
        self.uses[kind][path] = None
        if is_python and (by := self._asked_by()):
            self.by_libraries.setdefault((kind, path, by), _stamp(kind, path))

    def _asked_by(self) -> tuple[str, ...]:
        """The source files of the libraries whose code asks now, below the import of the
        project."""
        found = set[str]()
        frame = sys._getframe(2)
        while frame is not None and (name := frame.f_code.co_filename) != self._until:
            if name not in self._libraries:
                keeps_nothing = name.startswith(("<", _HERE, *STANDARD_LIBRARY, *self._own))
                is_project = name.startswith(self.under) and _INSTALLED not in name
                self._libraries[name] = not (keeps_nothing or is_project)
            if self._libraries[name]:
                found.add(name)
            frame = frame.f_back
        return tuple(sorted(found))

    def read(self, path: str) -> None:
        self.note("file", path)

    def load(self, path: str) -> None: ...

    hand_on = read

    def write(self, path: str, *, anew: bool) -> None:
        self.note("file", path)

    def list(self, path: str) -> None:
        self.note("dir", path)

    def ask(self, path: str) -> None:
        self.note("link", path)

    def look_for(self, folder: str, module: str, names: Collection[str] | None = None) -> None:
        """Python lists the directory only once in a process."""
        self.note("dir", folder)

    def found(self, path: str, what: int) -> None: ...
    def make(self, path: str) -> None: ...
    def remove(self, path: str) -> None: ...
    def variable(self, name: str, *, by_project: bool) -> None: ...
    def search(self, program: str) -> None: ...
    def all_variables(self) -> None: ...
    def start(self, program: str) -> None: ...
    def network(self, address: object) -> None: ...
    def set_variable(self, name: str) -> None: ...
    def imported(self, module: str) -> None: ...

    def line_number(self) -> None: ...

    def unread(self, program: str, why: str) -> None: ...

    def failed(self, error: Exception) -> None:
        _missed[f"the watch itself failed, and what was asked then is not known: {error!r}"] = None


_load: _Load | None = None
_held: _library.Library | None = None
_missed: dict[str, None] = {}
_create = importlib.machinery.ExtensionFileLoader.create_module
_KINDS = {"r": "file", "w": "file", "b": "file", "d": "dir", "s": "link", "l": "link"}


def load_begins(
    root: str,
    *,
    until: str,
    own: tuple[str, ...] = (),
    library: str | None = None,
    scratch: str | None = None,
) -> None:
    """Forgets the load before, and notes from now on what is read below `root`. `until` is the
    source file of the host whose code imports the project, and `own` has the directories of the
    host's code. With `library`, the library that `write_library` wrote, C code is heard too, and
    `scratch` is a directory for its notes."""
    global _load, _held
    own = tuple(os.path.join(path, "") for path in own)
    _hooks.install(own)
    load = _Load(root, until, own)
    if _load is not None:
        load_is_over()
        load.before = {**_load.before, **_load.by_libraries}
    _load = load
    _missed.clear()
    if library is None or scratch is None:
        _missed["nobody watched the C code of the load"] = None
    else:
        try:
            _held = _held or _library.loaded(library)
        except OSError as error:
            _missed[f"nobody watched the C code of the load: {error}"] = None
        else:
            load.scratch = scratch
    load_goes_on()


def load_goes_on() -> None:
    """Notes what is read from now on too, as one more file of the same load is imported."""
    if _load is None:
        raise RuntimeError("no load has begun")
    _hooks.listener = _load
    if _held is not None and _load.scratch is not None and _load.notes is None:
        try:
            _load.notes = _held.begin(_load.scratch)
        except OSError as error:
            _missed[f"nobody watched the C code of the load: {error}"] = None
        importlib.machinery.ExtensionFileLoader.create_module = _create_module  # type: ignore[method-assign]


def load_is_over() -> None:
    if _load is None:
        return
    if _hooks.listener is _load:
        _hooks.listener = None
        if replaced := _hooks.replaced():
            _missed[_hooks.REPLACED.format(replaced)] = None
    _end_notes(_load)
    importlib.machinery.ExtensionFileLoader.create_module = _create  # type: ignore[method-assign]


@functools.wraps(_create)
def _create_module(self: Any, spec: Any) -> Any:
    # Loaded here, it is heard before its first own code runs. Python then finds it so.
    if _held is not None:
        with contextlib.suppress(OSError):  # and Python says why
            ctypes.PyDLL(os.path.abspath(spec.origin), sys.getdlopenflags())
            _held.tables()
    return _create(self, spec)


def _end_notes(load: _Load) -> None:
    if _held is None or load.notes is None:
        return
    _held.end()
    notes, lost = _library.read(load.notes)
    os.unlink(load.notes)
    load.notes = None
    if lost:
        _missed[_library.LOST.format(lost)] = None
    for kind, text in notes:
        if kind == "L":
            _missed[_library.OWN_CALLS.format(text)] = None
        if kind == "I":
            _missed[_library.MODULES.format(text)] = None
        if kind == "i":
            folder, _, module = normal(text).rpartition("/")
            for _, name in names_of_modules([(folder, module)]):
                path = f"{folder}/{name}"
                load.note("link", path, is_python=False)
        if kind in _KINDS:
            load.note(_KINDS[kind], normal(text), is_python=False)


def questions() -> tuple[list[dict[str, str]], tuple[int, int]]:
    """The engine's questions about what was read, with how long ago the load began, in
    nanoseconds, and when that was by the system's clock."""
    if _load is None:
        raise RuntimeError("no load has begun")
    asked = [
        {kind: path[len(_load.under) :] or "."}
        for kind, paths in _load.uses.items()
        for path in sorted(paths)
    ]
    then, at = _load.since
    return asked, (time.monotonic_ns() - then, at)


def load_missed() -> list[str]:
    """What nobody watched in the load, each in words for the user."""
    return list(_missed)


def kept_by_a_library() -> tuple[str, str] | None:
    """A library that read a file in an earlier load and did not ask for it in this one, though the
    file is another one now, and that file. The library has the old value, or can have it."""
    if _load is None:
        return None
    for (kind, path, by), stamp in _load.before.items():
        if (kind, path, by) not in _load.by_libraries and _stamp(kind, path) != stamp:
            return by[0], path[len(_load.under) :]
    return None


def _stamp(kind: str, path: str) -> _Stamp:
    points = None
    if kind == "link":
        with contextlib.suppress(OSError):
            points = posix.readlink(path)
    found = there(path)
    if found is None:
        return None if points is None else (points,)
    return points, found.st_ctime_ns, found.st_ino, found.st_size
