"""What Python itself does in this process: files, directories, looks at a path, variables.

Python tells each file that it opens and each directory that it lists (its audit events). It does
not tell who asks what is at a path, or for a variable, so `os.stat` and its like and `os.environ`
get a function of ours before their own.
"""

from __future__ import annotations

import _collections_abc
import builtins
import functools
import importlib._bootstrap_external
import importlib.machinery
import os
import pathlib
import posix
import sys
import types
from collections.abc import Callable, Iterator
from typing import Any, Protocol

import incremental_watch._texts as _texts
from incremental_watch._places import PACKAGES, STANDARD_LIBRARY, normal, whole

_WRITES = os.O_WRONLY | os.O_RDWR
_ANEW = os.O_TRUNC | os.O_EXCL
IMPORTS = "<frozen importlib"
# Python's own `importlib.metadata`, and the package that came before it.
_OF_PACKAGES = ("/importlib/metadata/__init__.py", "/importlib_metadata/__init__.py")
_SOURCES = (".py", ".pyc", ".so")
_MESSAGES = ("/warnings.py", "/traceback.py")
_OF_LINES = ("/inspect.py", "/traceback.py")
_OF_PATHS = (os.path.dirname(pathlib.__file__), "<frozen genericpath>", "<frozen posixpath>")
_OF_VARIABLES = {
    "<frozen os>",
    "<frozen _collections_abc>",
    os.__file__,
    _collections_abc.__file__,
}
_ASKS_ALL = {"stat", "lstat", "getsize", "getmtime", "getatime", "getctime"}
_STARTS = {
    "subprocess.Popen",
    "os.system",
    "os.posix_spawn",
    "os.exec",
    "os.fork",
    "os.forkpty",
    "pty.spawn",
}
_HEARD = _STARTS | {
    *("open", "os.listdir", "os.scandir", "os.mkdir", "os.rename", "os.link", "os.symlink"),
    *("os.remove", "os.rmdir", "import", "ctypes.dlopen", "socket.connect", "sys._getframe"),
}


class Listener(Protocol):
    """Who is told. Each path is absolute."""

    hears_all: bool
    """Whether it hears imports and what the host's own code uses too."""

    def read(self, path: str) -> None: ...
    def write(self, path: str, *, anew: bool) -> None: ...
    def list(self, path: str) -> None: ...
    def ask(self, path: str) -> None: ...
    def look_for(self, folder: str, module: str) -> None: ...
    def make(self, path: str) -> None: ...
    def remove(self, path: str) -> None: ...
    def variable(self, name: str, *, by_project: bool) -> None: ...
    def set_variable(self, name: str) -> None: ...
    def named(self, name: str) -> None: ...
    def search(self, program: str) -> None: ...
    def all_variables(self) -> None: ...
    def start(self, program: str) -> None: ...
    def network(self, address: object) -> None: ...
    def line_number(self) -> None: ...
    def unread(self, program: str, why: str) -> None: ...


listener: Listener | None = None
own: tuple[str, ...] = ()
_libraries: tuple[str, ...] = ()
# The names that `os.environ` gave to somebody who went through all of them.
_passed: dict[int, str | bytes] = {}
_is_installed = False
_asks = False
_looks: dict[str, Callable[..., Any]] = {}
_kind_of_environment = type(os.environ)
_import_system: Any = importlib._bootstrap_external
_FINDS = importlib.machinery.FileFinder.find_spec.__code__
_path_time: Callable[[str], os.stat_result] | None = None


def install(host: tuple[str, ...]) -> None:
    """Puts everything in its place, once in a process. `host` is where the host's own code lies:
    what that asks is not told."""
    global own, _libraries, _is_installed
    own = host
    installed = os.path.dirname(__file__), sys.prefix, sys.base_prefix, "/usr"
    _libraries = (*host, *(os.path.join(path, "") for path in installed))
    if _is_installed:
        return
    _is_installed = True
    sys.addaudithook(_hear)
    for name in ("stat", "lstat", "access", "readlink"):
        _put_before(name)
    _put_before_modules()
    _put_before_variables()


def forget() -> None:
    """A stage begins: what an earlier one went through is no longer known."""
    _passed.clear()


def caller(depth: int) -> types.FrameType:
    """The frame that is so many calls above the one that asks. Python tells each hook of this
    question too, and here it is not the project that asks it."""
    global _asks
    _asks = True
    frame = sys._getframe(depth + 1)
    _asks = False
    return frame


def _asker(depth: int = 2) -> str:
    """The file of the code that asks, without Python's own library."""
    frame: types.FrameType | None = caller(depth)
    while frame is not None and frame.f_code.co_filename.startswith(STANDARD_LIBRARY):
        frame = frame.f_back
    return "" if frame is None else frame.f_code.co_filename


def behind(frame: types.FrameType) -> types.FrameType | None:
    """The host can stand in the way of each import, as a finder of `sys.meta_path` or in the place
    of `__import__` or `import_module`. For a frame of the host: who imports through it, or None
    where the host does."""
    last = frame
    while frame.f_code.co_filename.startswith(own) and frame.f_back is not None:
        last, frame = frame, frame.f_back
    code, imports = last.f_code, (builtins.__import__, importlib.import_module)
    is_finder = code.co_name == "find_spec" and frame.f_code.co_filename.startswith(IMPORTS)
    is_import = any(code is getattr(one, "__code__", None) for one in imports)
    return frame if is_finder or is_import else None


def _is_import_of_host(depth: int) -> bool:
    frame: types.FrameType | None = caller(depth)
    while frame is not None:
        name = frame.f_code.co_filename
        if name.startswith(own):
            frame = behind(frame)
            if frame is None:
                return True
        elif name.startswith(STANDARD_LIBRARY):
            frame = frame.f_back
        else:
            return False
    return False


def _is_asked_by_project() -> bool:
    """Whether the project's own code names the variable, and no library that it calls."""
    frame: types.FrameType | None = caller(2)
    while frame is not None and frame.f_code.co_filename in _OF_VARIABLES:
        frame = frame.f_back
    return is_of_project("" if frame is None else frame.f_code.co_filename)


def is_of_project(file: str) -> bool:
    """Whether the code there is neither Python's, nor a library's, nor the host's."""
    return not file.startswith((*STANDARD_LIBRARY, *_libraries))


def _asks_all(look: str) -> bool:
    """Whether a look at a path is for its size or its time too. In the modules for paths it is
    for what is there alone, except where these hand on all of it."""
    frame: types.FrameType | None = caller(2)
    while frame is not None and frame.f_code.co_filename.startswith(_OF_PATHS):
        look, frame = frame.f_code.co_name, frame.f_back
    return look in _ASKS_ALL


def _is_for_a_message(told: Listener) -> bool:
    """Python opens a source file to print a line of it beside a warning or an error."""
    frame: types.FrameType | None = caller(2)
    message = name = ""
    while frame is not None and (name := frame.f_code.co_filename).startswith(STANDARD_LIBRARY):
        if not message and name.endswith(_MESSAGES):
            message = name
        frame = frame.f_back
    if message.endswith("/traceback.py") and is_of_project(name):
        told.line_number()
    return bool(message)


def _is_for_a_line() -> bool:
    """Whether the project's own code asks where in its source it is."""
    frame: types.FrameType | None = caller(2)
    while frame is not None and frame.f_code.co_filename.endswith(_OF_LINES):
        frame = frame.f_back
    return frame is not None and is_of_project(frame.f_code.co_filename)


def _is_import(depth: int = 2) -> bool:
    return caller(depth).f_code.co_filename.startswith(IMPORTS)


def _is_for_packages() -> bool:
    """It lists each place of `sys.path`, and asks for its time before it takes that list again."""
    return caller(2).f_code.co_filename.endswith(_OF_PACKAGES)


def _hear(event: str, given: tuple[Any, ...]) -> None:
    told = listener
    if told is None or _asks or event not in _HEARD:
        return
    if event == "open":
        path, _, flags = given
        if path is None or type(path) is int:
            return
        path = whole(path)
        if not told.hears_all:
            if path.endswith(_SOURCES) and (_is_import() or _is_for_a_message(told)):
                return
            if _asker().startswith(own):
                return
        if not flags & _WRITES:
            told.read(path)
        else:
            goes_on = flags & os.O_RDWR or flags & os.O_APPEND
            told.write(path, anew=bool(flags & _ANEW or not goes_on))
    elif event in {"os.listdir", "os.scandir"}:
        path = given[0]
        if type(path) is int:
            return
        if told.hears_all or not (_is_import() or _asker().startswith(own)):
            if told.hears_all or not _is_for_packages():
                told.list(whole(path or "."))
            else:
                told.look_for(whole(path or "."), PACKAGES)
    elif event == "os.mkdir":
        if given[2] == -1:
            told.make(whole(given[0]))
    elif event in {"os.rename", "os.link"}:
        if given[2] == given[3] == -1:
            told.write(whole(given[1]), anew=True)
            if event == "os.rename":
                told.remove(whole(given[0]))
    elif event in {"os.remove", "os.rmdir"}:
        if given[1] == -1:
            told.remove(whole(given[0]))
    elif event == "os.symlink":
        if given[2] == -1:
            told.write(whole(given[1]), anew=True)
    elif event == "import" or event == "ctypes.dlopen":
        library = given[event == "import"]  # a shared one: of a module in Python, there is no path
        if isinstance(library, str | bytes) and os.sep in os.fsdecode(library):
            told.read(whole(library))
    elif event == "socket.connect":
        told.network(given[1])
    elif event == "sys._getframe":
        if _is_for_a_line():
            told.line_number()
    elif event in _STARTS:
        program = _program(given[0]) if given else "a process that it forked"
        if event == "subprocess.Popen" and "/" not in program:
            told.search(program)
        if event == "os.system":
            program = "sh"
            _hear_text(told, (program, (program, "-c", given[0]), None, None))
        elif event == "subprocess.Popen":
            _hear_text(told, given)
        elif event in {"os.exec", "os.posix_spawn"}:
            _hear_text(told, (*given[:2], None, given[2]))
        told.start(program)


def _hear_text(told: Listener, given: tuple[Any, ...]) -> None:
    """A started program does not say which variables it takes, but its command or script does."""
    global listener
    program, words, folder, variables = given
    if isinstance(words, str | bytes | os.PathLike):
        words = [words]
    listener = None
    try:
        text = _texts.look(
            _program(program), [_program(word) for word in words], whole(folder or "."), variables
        )
    except Exception as error:  # what is wrong with the command, Python says itself
        text = _texts.Text(set(), None, repr(error))
    finally:
        listener = told
    if text.file is not None:
        told.read(normal(text.file))
    for name in sorted(text.names):
        told.named(name)
    if text.missed is not None:
        told.unread(_program(program), text.missed)


def _program(given: object) -> str:
    return os.fsdecode(given) if isinstance(given, str | bytes | os.PathLike) else str(given)


def _looked_for() -> str | None:
    """The program for which Python goes through `PATH` now, or nothing where it is about to start
    one, which is told then. None where somebody asks for `PATH` itself."""
    frame: types.FrameType | None = caller(2)
    while frame is not None and frame.f_code.co_filename.startswith(STANDARD_LIBRARY):
        if frame.f_code.co_name == "get_exec_path":
            return ""
        if frame.f_code.co_name == "which":
            return os.path.basename(os.fsdecode(frame.f_locals["cmd"]))
        frame = frame.f_back
    return None


def replaced() -> str | None:
    """What the project put something else in the place of, so that it is not heard."""
    for name, look in _looks.items():
        if getattr(os, name) is not look:
            return f"os.{name}"
    if _path_time is None or _import_system._path_stat is not _path_time:
        return "the import system's look at a directory"
    return None if type(os.environ) is _kind_of_environment else "os.environ"


def _put_before(name: str) -> None:
    real: Callable[..., Any] = getattr(posix, name)

    @functools.wraps(real)
    def look(path: Any, *args: Any, **named: Any) -> Any:
        told = listener
        is_path = isinstance(path, str | bytes | os.PathLike)
        if is_path:
            path = os.fspath(path)
        if told is None or not is_path or args[1:] or named.get("dir_fd") is not None:
            return real(path, *args, **named)
        if told.hears_all or not _asker().startswith(own):
            place = whole(path)
            if not told.hears_all and _is_for_packages():
                told.look_for(place, PACKAGES)
            elif told.hears_all or not (place.endswith(".py") and _is_for_a_message(told)):
                (told.read if _asks_all(name) else told.ask)(place)
        return real(path, *args, **named)

    look.__module__ = "os"  # where pickle finds it
    setattr(os, name, look)
    _looks[name] = look
    for group in ("supports_dir_fd", "supports_fd", "supports_follow_symlinks"):
        if real in getattr(os, group):
            getattr(os, group).add(look)
    if real in os.supports_effective_ids:
        os.supports_effective_ids.add(look)


def _put_before_modules() -> None:
    """The import system lists a directory once and keeps the names, so a later question for a
    module that is not there makes no call. But it asks for the time of each directory in which it
    looks for one."""
    global _path_time
    real = getattr(_import_system, "_path_stat", None)
    if real is None or {"_path_stat", "fullname"} - {*_FINDS.co_names, *_FINDS.co_varnames}:
        return  # and `replaced` says it

    @functools.wraps(real)
    def _path_stat(path: str) -> os.stat_result:
        told = listener
        if told is not None and not told.hears_all:
            frame = caller(1)
            if frame.f_code is _FINDS:
                if not _is_import_of_host(3):
                    told.look_for(whole(path), frame.f_locals["fullname"])
        return real(path)

    _import_system._path_stat = _path_time = _path_stat


def _is_passed(key: str | bytes) -> bool:
    """Whether the name is one that `os.environ` gave. Python has each string of one letter once,
    so with one of these only the next question counts as that of a copy."""
    address = object.__hash__(key)
    return address in _passed and (len(key) > 1 or _passed.pop(address, None) is not None)


def _put_before_variables() -> None:
    kind: Any = _kind_of_environment
    get, each, put = kind.__getitem__, kind.__iter__, kind.__setitem__

    def __getitem__(self: Any, key: Any) -> Any:
        told = listener
        if told is not None and isinstance(key, str | bytes) and not _is_passed(key):
            if key in {"PATH", b"PATH"} and (program := _looked_for()) is not None:
                if program:
                    told.search(program)
            elif not _asker().startswith(own):
                told.variable(os.fsdecode(key), by_project=_is_asked_by_project())
        return get(self, key)

    def __iter__(self: Any) -> Iterator[Any]:
        """Whoever takes all of them, such as a copy for a program, asks for no one of them."""
        told = listener
        if told is None or _asker().startswith(own):
            yield from each(self)
            return
        told.all_variables()
        for key in each(self):
            _passed[object.__hash__(key)] = key
            yield key

    def __setitem__(self: Any, key: Any, value: Any) -> None:
        put(self, key, value)
        if listener is not None and _is_asked_by_project():
            listener.set_variable(os.fsdecode(key))

    kind.__getitem__, kind.__iter__, kind.__setitem__ = __getitem__, __iter__, __setitem__
