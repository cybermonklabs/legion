"""The library of C code that hears what C code does, here and in each program that is started.

It is loaded before all others (`LD_PRELOAD`), so that its functions stand before those of the C
library, and it gives itself to each program. What it hears goes to a file that all of them map.
`watch/watch.c` describes the format.
"""

from __future__ import annotations

import ctypes
import hashlib
import itertools
import os
import pathlib
import struct
import tempfile
from collections.abc import Iterator, Mapping

NOTES = "INCREMENTAL_WATCH"
_FIRST = "LD_PRELOAD"
_MAGIC = b"WATCH\0\0\1"
_USED, _LOST = 8, 24
_TAKEN = 1 << 31

_numbers = itertools.count()


class Library:
    """The library as this process has it."""

    def __init__(self, held: ctypes.CDLL) -> None:
        self._begin, self._end = held.watch_begin, held.watch_end
        self._begin.argtypes, self._begin.restype = [ctypes.c_char_p], ctypes.c_int
        self._end.argtypes, self._end.restype = [], None
        self._note = held.watch_note
        self._note.argtypes, self._note.restype = [ctypes.c_char, ctypes.c_char_p], None
        self._tables = held.watch_tables
        self._tables.argtypes, self._tables.restype = [], ctypes.c_int
        self._keep = held.watch_keep
        self._keep.argtypes, self._keep.restype = [ctypes.c_char_p], ctypes.c_int

    def begin(self, notes: str) -> str | None:
        """Notes from now on, or says why it can't."""
        error = self._begin(os.fsencode(notes))
        return os.strerror(error) if error else None

    def end(self) -> None:
        self._end()

    def note(self, kind: bytes, path: str) -> None:
        self._note(kind, os.fsencode(path))

    def tables(self) -> str | None:
        """For a process that was not started with the library: puts its functions into the tables
        of each library that was loaded since the last call. Says why where it can't."""
        changed = self._tables()
        return os.strerror(-changed) if changed < 0 else None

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
    return Library(ctypes.CDLL(path))


def new_notes(directory: str) -> str:
    """A path for the notes of one stage, which nobody else has."""
    os.makedirs(directory, exist_ok=True)
    return f"{directory}/{os.getpid()}-{next(_numbers)}.notes"


def read(notes: str) -> tuple[list[tuple[str, str]], int]:
    """The notes in the order in which they came, as kind and text, and how many were lost."""
    with open(notes, "rb") as file:
        data = file.read()
    if data[:8] != _MAGIC:
        raise ValueError(f"{notes} has no notes")
    (used,), (lost,) = struct.unpack_from("<Q", data, _USED), struct.unpack_from("<Q", data, _LOST)
    found = list(_records(data, _start(data), min(used, len(data))))
    torn = sum(1 for kind, _ in found if not kind)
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
