"""The library of C code that hears what C code does, here and in each program that is started.

It gives itself to each program, which loads it before all others (`LD_PRELOAD`), so that its
functions stand before those of the C library. What it hears goes to a file that all of them map.
`watch/watch.c` describes the format.
"""

from __future__ import annotations

import contextlib
import ctypes
import functools
import hashlib
import itertools
import os
import pathlib
import struct
import tempfile
from collections.abc import Generator, Iterator

from incremental_watch._places import Places


NOTES = "INCREMENTAL_WATCH"
UNWATCHED = "nobody watched what {} used: {}"
NO_LIBRARY = "there is no library here that could hear it"
"""In each text about what only the library hears, where there is none."""
LOST = "{} uses of C code or programs found no place in the notes"
OWN_CALLS = "{} can use files that nobody hears: it calls the kernel itself"
MODULES = "{} looked for modules, and nobody heard which: one that appears does not run this stage"
_MAGIC = b"WATCH\0\0\1"
_USED, _LOST = 8, 24
_TAKEN = 1 << 31

_LINKS = "/proc/self"  # a directory with a link in it

_numbers = itertools.count()


class Library:
    """The library as this process has it."""

    def __init__(self, held: ctypes.CDLL) -> None:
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
        self._keep = held.watch_keep
        self._keep.argtypes, self._keep.restype = [ctypes.c_char_p], ctypes.c_int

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
            with contextlib.suppress(OSError):
                os.makedirs(place, exist_ok=True)
            again = self._begin(os.fsencode(notes))
            if not again:
                return notes
            error = error or again
        raise OSError(error, os.strerror(error), directory)

    def end(self) -> None:
        self._end()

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


@functools.cache
def loaded(path: str) -> Library:
    """The library, which this process loads now."""
    return Library(ctypes.CDLL(path))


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
