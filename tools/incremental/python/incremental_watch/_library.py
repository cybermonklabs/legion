"""The library of C code that hears what C code does, here and in each program that is started.

It is loaded before all others (`LD_PRELOAD`), so that its functions stand before those of the C
library, and it gives itself to each program. What it hears goes to a file that all of them map.
`watch/watch.c` describes the format.
"""

from __future__ import annotations

import contextlib
import ctypes
import errno
import hashlib
import itertools
import os
import pathlib
import posix
import struct
import tempfile
from collections.abc import Callable, Generator, Iterator, Mapping

from incremental_watch._hooks import quiet

NOTES = "INCREMENTAL_WATCH"
LOST = "{} uses of C code or programs found no place in the notes"
OWN_CALLS = "{} can use files that nobody hears: it calls the kernel itself"
MODULES = "{} looked for modules, and nobody heard which: one that appears does not run this stage"
_FIRST = "LD_PRELOAD"
_MAGIC = b"WATCH\0\0\1"
_USED, _LOST = 8, 24
_TAKEN = 1 << 31

_LINKS = "/proc/self"  # a directory with a link in it

_numbers = itertools.count()


class Library:
    """The library as this process has it."""

    def __init__(self, held: ctypes.CDLL, *, was_first: bool = True) -> None:
        self._was_first = was_first
        self._begin, self._end = held.watch_begin, held.watch_end
        self._begin.argtypes, self._begin.restype = [ctypes.c_char_p], ctypes.c_int
        self._end.argtypes, self._end.restype = [], None
        self._note = held.watch_note
        self._note.argtypes, self._note.restype = [ctypes.c_char, ctypes.c_char_p], None
        self._tables = held.watch_tables
        self._tables.argtypes, self._tables.restype = [], ctypes.c_int
        self._own_listing = held.watch_own_listing
        self._own_listing.argtypes, self._own_listing.restype = [ctypes.c_int], None
        self._learn = held.watch_learn
        self._learn.argtypes, self._learn.restype = [ctypes.c_int], ctypes.c_int
        self._keep = held.watch_keep
        self._keep.argtypes, self._keep.restype = [ctypes.c_char_p], ctypes.c_int

    def begin(self, directory: str) -> str:
        """Notes from now on, in a new file in this directory. Not each file system can hold one
        that many processes write to at once, so there are two more places."""
        error = 0
        for place in (directory, "/dev/shm", tempfile.gettempdir()):
            notes = f"{place}/{os.getpid()}-{next(_numbers)}.notes"
            with contextlib.suppress(OSError):
                os.makedirs(place, exist_ok=True)
            again = self._begin(os.fsencode(notes))
            if not again:
                if not self._was_first:
                    self.tables()
                self._see_entries()
                return notes
            error = error or again
        raise OSError(error, os.strerror(error), directory)

    def _see_entries(self) -> None:
        """Python announces no look by an entry of `os.scandir`. The library tells one by its place
        in Python's code, which it sees here, once in a process, for each way to look."""
        if self._learn(0):
            return
        ways: list[Callable[[os.DirEntry[str]], object]] = [
            os.DirEntry.stat,
            lambda entry: entry.stat(follow_symlinks=False),
            os.DirEntry.is_dir,
            os.DirEntry.is_file,
        ]
        with quiet():
            folder = posix.open(_LINKS, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
            self._learn(1)
            try:
                for look, place in itertools.product(ways, (_LINKS, folder)):
                    with posix.scandir(place) as entries:
                        look(next(entry for entry in entries if entry.name == "exe"))
            finally:
                known = self._learn(0)
                posix.close(folder)
        if not known:
            self.end()
            raise OSError(errno.ENOSYS, "it can't tell the looks of os.scandir in this Python")

    def end(self) -> None:
        self._end()

    def note(self, kind: bytes, path: str) -> None:
        self._note(kind, os.fsencode(path))

    @contextlib.contextmanager
    def own_listing(self) -> Generator[None]:
        """While this thread lists a directory for the watch. The library takes a look at a path in
        a directory that `os.scandir` listed for one at its size and time."""
        self._own_listing(1)
        try:
            yield
        finally:
            self._own_listing(0)

    def tables(self) -> None:
        """For a process that was not started with the library: puts its functions into the tables
        of each library that was loaded since the last call."""
        changed = self._tables()
        if changed < 0:
            raise OSError(-changed, os.strerror(-changed))

    def keep(self, directory: str) -> None:
        """Where the answers about a program or a library are kept from one run to the next."""
        os.makedirs(directory, exist_ok=True)
        self._keep(os.fsencode(directory))


def write(library: bytes, directory: str) -> str:
    """The library as a file, which is written once for all runs, and never changed."""
    path = pathlib.Path(
        directory, f"watch-{hashlib.blake2b(library, digest_size=8).hexdigest()}.so"
    )
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as made:
            made.write(library)
        os.chmod(made.name, 0o755)
        os.replace(made.name, path)
    return str(path)


def environment(given: Mapping[str, str], library: str | None) -> dict[str, str]:
    """The variables for a process in which stages run. It has to be started with them."""
    if library is None:
        return dict(given)
    others = given.get(_FIRST)
    return {**given, _FIRST: f"{library}:{others}" if others else library, NOTES: ""}


def here() -> Library | None:
    """The library, where this process was started with it."""
    try:
        return Library(ctypes.CDLL(None))
    except AttributeError:
        return None


def loaded(path: str) -> Library:
    """The library in a process that was not started with it (`Library.tables`)."""
    return Library(ctypes.CDLL(path), was_first=False)


def read(notes: str) -> tuple[list[tuple[str, str]], int]:
    """The notes in the order in which they came, as kind and text, and how many were lost."""
    with open(notes, "rb") as file:
        data = file.read()
    if data[:8] != _MAGIC:
        raise ValueError(f"{notes} has no notes")
    (used,), (lost,) = struct.unpack_from("<Q", data, _USED), struct.unpack_from("<Q", data, _LOST)
    found = list(_records(data, _start(data), min(used, len(data))))
    torn = sum(1 for kind, _ in found if not kind)
    # A writer that was killed can have taken the next place and not said so yet.
    torn += used + 4 <= len(data) and struct.unpack_from("<I", data, used)[0] != 0
    return [one for one in found if one[0]], lost + torn


def _start(data: bytes) -> int:
    return struct.unpack_from("<Q", data, 32)[0]


def _records(data: bytes, at: int, end: int) -> Iterator[tuple[str, str]]:
    size_of = struct.Struct("<I").unpack_from
    while at + 4 <= end:
        (size,) = size_of(data, at)
        if not size:  # its writer was killed before it could say how long it is
            yield "", ""
            return
        length = size & ~_TAKEN
        text = data[at + 4 : at + 4 + length]
        yield ("", "") if size & _TAKEN else (chr(text[0]), os.fsdecode(text[1:]))
        at += (4 + length + 7) & ~7
