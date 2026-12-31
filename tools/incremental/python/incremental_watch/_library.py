"""The library of C code that hears what C code does, here and in each program that is started.

It gives itself to each program, which loads it before all others (`LD_PRELOAD`), so that its
functions stand before those of the C library. What it hears goes to a file that all of them map.
`watch/watch.c` describes the format.
"""

from __future__ import annotations

import contextlib
import errno
import fcntl
import functools
import hashlib
import itertools
import os
import pathlib
import posix
import signal
import struct
import sys
import tempfile
import time
from collections.abc import Callable, Generator, Iterator
from typing import TYPE_CHECKING, Any

from incremental_watch._places import Places, there, told

if TYPE_CHECKING:
    import ctypes


NOTES = "INCREMENTAL_WATCH"
UNWATCHED = "nobody watched what {} used: {}"
NO_LIBRARY = "there is no library here that could hear it"
"""In each text about what only the library hears, where there is none."""
DEAF = "nobody hears what C code and programs use here: {}"
"""In the text of each stage of a process that has no library, though the host gave one."""
NOT_WRITTEN = "the library that hears C code is not there whole, and cannot be written: {}"
NOT_CONNECTED = "the calls of this Python to the C library cannot be led to another library"
BY_NAME = (
    "nobody hears a function of the C library here that is asked for by its name, as `ctypes` does:"
    " it can have read files"
)
NOT_STARTED = "it did not start, and nobody knows what that depends on"
"""In the text about a program that did not start for another cause than what is at its path, who may
run that and what it names to run it. What the stage makes of that counts for no other run."""
FAILED = "a call for it failed for a cause that can be over the next time, as too many open files"
"""In the text about a path. What the stage makes of that counts for no other run."""
LOST = "{} uses of C code or programs found no place in the notes"
OWN_CALLS = "{} can use files that nobody hears: it calls the kernel itself"
MODULES = "{} looked for modules, and nobody heard which: one that appears does not run this stage"
_MAGIC = b"WATCH\0\0\1"
_USED, _LOST, _FIRST_NOTE, _TURN = 8, 24, 32, 32816
_TAKEN = 1 << 31
_MOST_AT_ONCE = 1 << 26
"""So many bytes of notes are read while no other thread runs."""

_LINKS = "/proc/self"  # a directory with a link in it

_numbers = itertools.count()


class Library:
    """The library as this process has it."""

    def __init__(self, held: ctypes.CDLL) -> None:
        import ctypes

        self._held = held
        self._begin, self._end = held.watch_begin, held.watch_end
        self._begin.argtypes, self._begin.restype = [ctypes.c_char_p], ctypes.c_int
        self._end.argtypes, self._end.restype = [], None
        self._note = held.watch_note
        self._note.argtypes, self._note.restype = [ctypes.c_char, ctypes.c_char_p], None
        self._own_listing = held.watch_own_listing
        self._own_listing.argtypes, self._own_listing.restype = [ctypes.c_int], None
        self._places = held.watch_places
        self._places.argtypes = [ctypes.c_char_p, ctypes.c_uint64]
        self._places.restype = ctypes.c_int
        self._told: Places | None = None
        self._looks = held.watch_looks
        self._looks.argtypes, self._looks.restype = [], ctypes.c_uint64
        self._is_ours = held.watch_is_ours
        self._is_ours.argtypes, self._is_ours.restype = [ctypes.c_void_p], ctypes.c_int
        self._is_connected = False
        self.hears_names = False
        """Whether who asks for a function of the C library by its name gets one that is heard."""
        self._keep = held.watch_keep
        self._keep.argtypes, self._keep.restype = [ctypes.c_char_p], ctypes.c_int
        self._look = told_look(held)

        def keeps_lock(name: str, gives: type, *takes: type) -> Callable[..., Any]:
            """A function that keeps the lock of Python: no other thread runs until it is over."""
            return ctypes.PYFUNCTYPE(gives, *takes)((name, held))

        self._threads = keeps_lock(
            "watch_threads", ctypes.c_int, ctypes.POINTER(ctypes.c_int), ctypes.c_int
        )
        self._threads_of_python = keeps_lock(
            *("watch_threads_of_python", ctypes.c_int),
            *(ctypes.POINTER(ctypes.c_int64), ctypes.c_int),
        )
        self._take = keeps_lock(
            *("watch_take", ctypes.c_int64, ctypes.c_char_p, ctypes.c_int, ctypes.c_uint64),
            *(ctypes.c_char_p, ctypes.c_uint64),
        )
        self._drop = keeps_lock("watch_drop", ctypes.c_int, ctypes.c_char_p)
        self._ready = keeps_lock("watch_ready", ctypes.c_int, ctypes.c_char_p)
        self._stop = held.watch_stop
        self._stop.argtypes, self._stop.restype = [], None
        self._place = ""  # where the notes are
        self._is_near = held.watch_is_near
        self._is_near.argtypes, self._is_near.restype = [ctypes.c_char_p], ctypes.c_int
        self._near = dict[str, bool]()
        self._numbers = (ctypes.c_int * 256)()
        self._states = (ctypes.c_int64 * 256)()
        self._room = ctypes.create_string_buffer(1 << 16)

    def add_hook(self, hook: Callable[..., None], events: tuple[str, ...]) -> bool:
        """Python calls this hook for these events alone from now on, as `sys.addaudithook` has it
        called for each one. False where that can't be."""
        import ctypes

        kind = ctypes.PYFUNCTYPE(ctypes.c_int, ctypes.py_object, ctypes.py_object)
        return kind(("watch_hook", self._held))(hook, events) == 0

    def begin(self, directory: str, places: Places) -> str:
        """Notes from now on, in a new file in this directory. Not each file system can hold one
        that many processes write to at once, so there are two more places. Of the libraries that
        the process has, it notes those that are not installed as read."""
        if places is not self._told:
            text = os.fsencode("\0".join((*places.installed_from_root(), "")))
            self._places(text, len(text))
            self._told = places
        error = 0
        for place in (directory, "/dev/shm", tempfile.gettempdir()):
            notes = f"{place}/{os.getpid()}-{next(_numbers)}.notes"
            if self._near.get(place):
                self._ready(os.fsencode(notes))
            again = self._begin(os.fsencode(notes))
            if again == errno.ENOENT:
                with contextlib.suppress(OSError):
                    os.makedirs(place, exist_ok=True)
                again = self._begin(os.fsencode(notes))
            if not again:
                told.is_listening, told.look = True, self._look[0]
                self._place = place
                if place not in _knows_mapped:  # this process has them mapped now, and nobody else
                    _knows_mapped[place] = _has_no_lease(notes) is True
                if not self._is_connected and not self._hears_python():
                    self.end()
                    os.unlink(notes)
                    raise OSError(NOT_CONNECTED)
                if not self._is_connected:
                    self._is_connected, self.hears_names = True, self._hears_a_name()
                return notes
            error = error or again
        raise OSError(error, os.strerror(error), directory)

    def _hears_python(self) -> bool:
        """Whether a look of Python itself comes to the library. In some builds sqlite, `ctypes` and
        others lie in the same file as Python, and are connected where that is."""
        before = self._looks()
        there(_LINKS)
        return self._looks() != before

    def _hears_a_name(self) -> bool:
        import ctypes

        found = ctypes.cast(ctypes.CDLL(None)["open"], ctypes.c_void_p)
        return bool(self._is_ours(found))

    def end(self) -> None:
        if told.is_listening:
            self._stop() if self._near.get(self._place) else self._end()
            told.is_listening = False

    def threads(self) -> list[int]:
        """The numbers that the kernel gives the threads of this process. Without a wait."""
        import ctypes

        while (count := self._threads(self._numbers, len(self._numbers))) > len(self._numbers):
            self._numbers = (ctypes.c_int * (2 * count))()
        return self._numbers[: max(count, 0)]

    def threads_of_python(self) -> dict[int, bool]:
        """Those that Python knows, each with whether code of it is at work there. A new one is here
        as soon as it was asked for, before it runs. By numbers that no two of an interpreter have,
        at once or one after another; 0 is for all those of other interpreters."""
        import ctypes

        others = len(sys._current_frames())
        room = len(self._states)
        while (count := self._threads_of_python(self._states, room)) > room:
            room = 2 * count
            self._states = (ctypes.c_int64 * room)()
        found = {abs(one): one > 0 for one in self._states[: max(count, 0)]}
        if others > sum(found.values()):
            found[0] = True
        return found

    def is_near(self, notes: str) -> bool:
        """Whether their directory is on a disk of this machine, or in its memory."""
        place = os.path.dirname(notes)
        if place not in self._near:
            self._near[place] = bool(self._is_near(os.fsencode(place)))
        return self._near[place]

    def take(self, notes: str, since: int, *, asks: bool) -> tuple[bytes, bytes] | None:
        """The head of the notes and what came since this place, without a wait. None where somebody
        else can have them. With `asks` the kernel says that."""
        import ctypes

        path = os.fsencode(notes)
        size = self._take(path, asks, since, self._room, len(self._room))
        if len(self._room) < size <= _MOST_AT_ONCE:
            self._room = ctypes.create_string_buffer(size)
            size = self._take(path, asks, since, self._room, size)
        if not _FIRST_NOTE + 8 <= size <= len(self._room):
            return None
        data = ctypes.string_at(self._room, size)
        return data[: _FIRST_NOTE + 8], data[_FIRST_NOTE + 8 :]

    def drop(self, notes: str) -> None:
        """Takes them away, without a wait."""
        if error := self._drop(os.fsencode(notes)):
            raise OSError(error, os.strerror(error), notes)

    def note(self, kind: bytes, path: str) -> None:
        self._note(kind, os.fsencode(path))

    @contextlib.contextmanager
    def own_listing(self) -> Generator[None]:
        """While this thread lists a directory for the watch, inside a hook of Python."""
        self._own_listing(1)
        try:
            yield
        finally:
            self._own_listing(0)

    def keep(self, directory: str) -> None:
        """Where the answers about a program or a library are kept from one run to the next."""
        os.makedirs(directory, exist_ok=True)
        self._keep(os.fsencode(directory))


def told_look(held: ctypes.CDLL) -> tuple[Callable[..., Any], object]:
    """The library's `watch_told_look` as a function of Python, which takes a tenth of the time that
    `ctypes` takes for a call, with what has to live as long as that."""
    import ctypes

    class Method(ctypes.Structure):  # `PyMethodDef`
        _fields_ = [
            ("name", ctypes.c_char_p),
            ("code", ctypes.c_void_p),
            ("flags", ctypes.c_int),
            ("text", ctypes.c_char_p),
        ]

    code = ctypes.cast(held.watch_told_look, ctypes.c_void_p)
    method = Method(b"look", code, 0x82)  # `METH_FASTCALL | METH_KEYWORDS`
    make = ctypes.pythonapi.PyCFunction_NewEx
    make = ctypes.PYFUNCTYPE(ctypes.py_object, ctypes.c_void_p, ctypes.py_object, ctypes.c_void_p)(
        ctypes.cast(make, ctypes.c_void_p).value
    )
    return make(ctypes.addressof(method), posix.DirEntry, None), method


def write(library: bytes, directory: str) -> str:
    """The library as a file, which is written once for all runs. A file of that name with other
    bytes is one that a power cut or a damaged disk left, and would end each process that loads it.
    It is replaced, never written into: a program that goes on can have it loaded."""
    path = pathlib.Path(
        directory, f"watch-{hashlib.blake2b(library, digest_size=8).hexdigest()}.so"
    )
    with contextlib.suppress(OSError):
        if path.read_bytes() == library:
            return str(path)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=path.parent) as own:
            made = pathlib.Path(own, path.name)
            made.write_bytes(library)
            made.chmod(0o755)
            made.replace(path)
    except OSError as error:
        raise OSError(error.errno, NOT_WRITTEN.format(error.strerror), str(path)) from error
    return str(path)


@functools.cache
def loaded(path: str) -> Library:
    """The library, which this process loads now. Only who has one takes the time for `ctypes`."""
    import ctypes

    return Library(ctypes.CDLL(path))


def read(notes: str) -> tuple[list[tuple[str, str]], int]:
    """The notes in the order in which they came, as kind and text, and how many were lost."""
    found, torn, lost = _read(notes, 0)
    return found, lost + len(torn)


class Notes:
    """The notes of a stage. A process that it started and that goes on after its end writes into
    them, and a program that this one starts finds the file by its name."""

    def __init__(self, path: str, held: Library | None = None) -> None:
        self.path = path
        self._held = held if held is not None and held.is_near(path) else None
        self.goes_on = False
        """Whether somebody could still write as they were read."""
        self.asked = 0
        """When they were read, by the system's clock in nanoseconds."""
        self._at = self._lost = 0
        self._torn = list[int]()
        self._has_others = False

    def is_forked(self) -> None:
        """This process is about to fork, and its child says so in the notes only once it runs."""
        self._has_others = True

    def is_in_doubt(self) -> bool:
        """Whether they stay because the kernel does not say if somebody still has them."""
        return self.goes_on and _knows_mapped.get(os.path.dirname(self.path)) is False

    def has_nobody(self) -> None:
        """Each process was asked, and none has them. The next call of `read` is the last."""
        self._has_others = False

    def read(self) -> tuple[list[tuple[str, str]], int]:
        """As the function `read`, what came since the last call. From now on each process notes
        anew what it noted before. The file goes once nobody can write into it."""
        self.asked = time.time_ns()
        if (found := self._read_at_once()) is not None:
            return found
        is_shared = _is_shared(self.path)
        end, now_lost = (0, 0) if is_shared is False else _next_turn(self.path)
        stays = self._has_others if is_shared is None else is_shared
        if stays and self.goes_on and not self._torn and (end, now_lost) == (self._at, self._lost):
            return [], 0
        found, torn, lost = _read(self.path, self._at)
        self._has_others |= any(kind in _SAYS_OF_OTHERS for kind, _ in found)
        self.goes_on = self._has_others if is_shared is None else is_shared
        said = lost - self._lost + len(torn)
        # One that is not whole yet comes with the next ones, unless its writer was killed.
        self._at = min([end, *(at for at in torn if at not in self._torn)])
        self._torn = torn
        self._lost = lost
        if not self.goes_on:
            os.unlink(self.path)
        return found, said

    def _read_at_once(self) -> tuple[list[tuple[str, str]], int] | None:
        """The same where nobody else has them, as after nearly every stage. A thread that computes
        would get the lock of Python after each call to the kernel, and the stage wait for it."""
        knows = _knows_mapped.get(os.path.dirname(self.path), False)
        if self._held is None or (self._has_others and not knows):
            return None
        if (taken := self._held.take(self.path, self._at, asks=knows)) is None:
            return None
        found, torn, lost = _noted(*taken, self._at)
        if not knows and any(kind in _SAYS_OF_OTHERS for kind, _ in found):
            return None
        self.goes_on = False
        self._held.drop(self.path)
        return found, lost - self._lost + len(torn)


_SAYS_OF_OTHERS = "PXSCk"
"""The kinds of the notes that a process can have made that goes on."""

_knows_mapped = dict[str, bool]()
"""By directory, whether the kernel says there that somebody has a file mapped who closed it. On an
overlay it does not: what is mapped there is the file below."""


def _is_shared(notes: str) -> bool | None:
    """Whether another process has them mapped, one that was only forked too. None: not known."""
    return _has_no_lease(notes) if _knows_mapped.get(os.path.dirname(notes)) else None


def _has_no_lease(notes: str) -> bool | None:
    """Whether the kernel refuses a lease because somebody has the file. None: it gives none here."""
    try:
        file = os.open(notes, os.O_RDONLY | os.O_CLOEXEC)
    except OSError:
        return None
    try:
        # The kernel gives this lease only where nobody has the file open or mapped to write. Who
        # opens it before the lease is given back makes a signal, and the usual one ends a process.
        fcntl.fcntl(file, fcntl.F_SETSIG, signal.SIGURG)
        fcntl.fcntl(file, fcntl.F_SETLEASE, fcntl.F_RDLCK)
    except BlockingIOError:
        return True
    except OSError:
        return None
    finally:
        os.close(file)
    return False


def _next_turn(notes: str) -> tuple[int, int]:
    """Gives where the notes ended just before it, and how many were lost."""
    file = os.open(notes, os.O_RDWR | os.O_CLOEXEC)
    try:
        used, lost, turn = (
            struct.unpack("<Q", os.pread(file, 8, at))[0] for at in (_USED, _LOST, _TURN)
        )
        os.pwrite(file, struct.pack("<Q", turn + 1), _TURN)
    finally:
        os.close(file)
    return used, lost


def _read(notes: str, since: int) -> tuple[list[tuple[str, str]], list[int], int]:
    """The notes from this place on, where those are that are not whole, and how many the file says
    were lost in all."""
    with open(notes, "rb") as file:
        head = file.read(_FIRST_NOTE + 8)
        if head[:8] != _MAGIC:
            raise ValueError(f"{notes} has no notes")
        used, first = (struct.unpack_from("<Q", head, at)[0] for at in (_USED, _FIRST_NOTE))
        file.seek(since or first)
        data = file.read(max(used - (since or first), 0) + 4)
    return _noted(head, data, since)


def _noted(head: bytes, data: bytes, since: int) -> tuple[list[tuple[str, str]], list[int], int]:
    """As `_read`, from the head of the file and what is there from this place on."""
    used, lost, first = (
        struct.unpack_from("<Q", head, at)[0] for at in (_USED, _LOST, _FIRST_NOTE)
    )
    begin = since or first
    found, torn = list[tuple[str, str]](), list[int]()
    for at, kind, text in _records(data, min(used - begin, len(data))):
        if kind:
            found.append((kind, text))
        else:
            torn.append(begin + at)
    # A writer that was killed can have taken the next place and not said so yet.
    if used - begin + 4 <= len(data) and struct.unpack_from("<I", data, used - begin)[0] != 0:
        torn.append(used)
    return found, torn, lost


def _records(data: bytes, end: int) -> Iterator[tuple[int, str, str]]:
    size_of, at = struct.Struct("<I").unpack_from, 0
    while at + 4 <= end:
        (size,) = size_of(data, at)
        if not size:  # its writer was killed before it could say how long it is
            yield at, "", ""
            return
        length = size & ~_TAKEN
        text = data[at + 4 : at + 4 + length]
        yield (at, "", "") if size & _TAKEN else (at, chr(text[0]), os.fsdecode(text[1:]))
        at += (4 + length + 7) & ~7
