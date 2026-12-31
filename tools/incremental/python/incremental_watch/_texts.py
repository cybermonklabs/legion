"""Which variables a started program can take, as far as the text shows it that it was started with.

A shell and Python take all variables at their start, and nobody hears which of them they use. But
the command or the script that a stage gives them names most of these.
"""

from __future__ import annotations

import os
import posix
import re
import stat
from collections.abc import Mapping, Sequence
from typing import Any, NamedTuple

from incremental_watch._places import on_path, stat_of

# In bytes. Nobody looks through a longer text.
LONGEST = 1 << 20
_SHELLS = {b"sh", b"bash", b"dash", b"zsh", b"ksh"}
_PYTHON = re.compile(rb"python[\d.]*t?")
_WORD = re.compile(rb"[A-Za-z_]\w*")
_IN_SHELL = re.compile(rb"\$\{?[#!]?([A-Za-z_]\w*)")
_IN_PYTHON = re.compile(
    rb"(?:environb?\s*(?:\[|\.\s*\w+\s*\()|getenvb?\s*\()\s*[bru]*[\"'](\w+)[\"']"
    rb"|[\"'](\w+)[\"']\s*(?:not\s+)?in\s+(?:\w+\.)*environ"
)
_FROM_INPUT = "it came from the program's input"
_known_as_no_script: set[tuple[str, int, int]] = set()


class Text(NamedTuple):
    names: set[str]
    file: str | None
    """Where the text was read, as a whole path."""
    missed: str | None
    """Why nobody looked through it."""


_NOTHING = Text(set(), None, None)


class _Unread(Exception):
    pass


def look(program: str, words: Sequence[str], folder: str, given: Mapping[Any, Any] | None) -> Text:
    """`words` are those of the command, the program's own name first, and `given` its variables,
    or None for those of this process. One that the stage gave another value does not count."""
    file = None
    try:
        kind = os.fsencode(os.path.basename(program))
        if kind in _SHELLS:
            text, file = _of_shell(words[1:])
        elif _PYTHON.fullmatch(kind):
            text, file = _of_python(words[1:])
        else:
            text, file = None, program if "/" in program else on_path(program)
            if file is None:
                return _NOTHING
            file = os.path.join(folder, file)
            text = _read(file, is_script=True)
            if text is None:
                return _NOTHING
            kind = _interpreter(text)
        if text is None:
            if file is None:
                return _NOTHING
            file = os.path.join(folder, file)
            text = _read(file)
    except _Unread as error:
        return Text(set(), file, str(error))
    except FileNotFoundError:
        return Text(set(), file, None)
    except OSError as error:
        return Text(set(), None, error.strerror)
    return Text(_names(text or b"", kind, given), file, None)


def _names(text: bytes, kind: bytes, given: Mapping[Any, Any] | None) -> set[str]:
    here: dict[bytes, bytes] = getattr(os.environ, "_data", {})
    found = {*_WORD.findall(text)} & here.keys()
    if kind in _SHELLS:
        found.update(_IN_SHELL.findall(text))
    elif _PYTHON.fullmatch(kind):
        found.update(one or other for one, other in _IN_PYTHON.findall(text))
    names = {os.fsdecode(name) for name in found}
    if type(given) is not dict:  # another mapping can be one of the project, whose code would run
        return names
    handed: dict[bytes, bytes | None] = {}
    for name, value in [*given.items()]:  # another thread can be changing it
        if isinstance(name, str | bytes):
            key = os.fsencode(name)
            handed[key] = os.fsencode(value) if isinstance(value, str | bytes) else here.get(key)
    return {name for name in names if handed.get(name.encode()) == here.get(name.encode())}


def _of_shell(words: Sequence[str]) -> tuple[bytes | None, str | None]:
    at, is_text = 0, False
    while at < len(words) and len(words[at]) > 1 and words[at][0] in "-+":
        word = words[at]
        at += 1
        if word == "--":
            break
        if word.startswith("--"):
            at += word in {"--rcfile", "--init-file"}
            continue
        is_text |= word[0] == "-" and "c" in word
        at += word[-1] in "oO"
    if at >= len(words) or words[at] == "-":
        raise _Unread(_FROM_INPUT)
    return (os.fsencode(words[at]), None) if is_text else (None, words[at])


def _of_python(words: Sequence[str]) -> tuple[bytes | None, str | None]:
    at = 0
    while at < len(words) and len(words[at]) > 1 and words[at][0] == "-":
        word = words[at]
        at += 1
        if word.startswith("--"):
            at += word == "--check-hash-based-pycs"
            continue
        for end, letter in enumerate(word[1:], 2):
            if letter == "c":
                return os.fsencode(word[end:] or words[at]), None
            if letter == "m":
                return None, None
            if letter in "hV?":
                return b"", None
            if letter in "WX":
                at += end == len(word)
                break
    if at >= len(words) or words[at] == "-":
        raise _Unread(_FROM_INPUT)
    return None, words[at]


def _interpreter(text: bytes) -> bytes:
    """The name of the program in the first line of a script."""
    words = text.partition(b"\n")[0][2:].split()
    names = [word.rpartition(b"/")[2] for word in words]
    if names[:1] == [b"env"]:
        names = [name for name in names[1:] if not name.startswith(b"-") and b"=" not in name]
    return names[0] if names else b"sh"


def _read(path: str, *, is_script: bool = False) -> bytes | None:
    """The text of the file, or None for a program that is no script."""
    found = stat_of(path)
    key = path, found.st_mtime_ns, found.st_size
    if is_script and key in _known_as_no_script:
        return None
    if not stat.S_ISREG(found.st_mode):
        raise _Unread("it is no file")
    if _is_open_here(found):
        raise _Unread("this process has the file open, and would lose its locks on it")
    file = posix.open(path, os.O_RDONLY | os.O_CLOEXEC)
    try:
        if is_script and posix.read(file, 2) != b"#!":
            _known_as_no_script.add(key)
            return None
        if found.st_size > LONGEST:
            raise _Unread(f"it has more than {LONGEST} bytes")
        text = posix.pread(file, LONGEST + 1, 0)
    finally:
        posix.close(file)
    if b"\0" in text:
        raise _Unread("it is no text")
    return text


def _is_open_here(found: os.stat_result) -> bool:
    """A process loses its locks on a file as soon as it closes the file anywhere."""
    for name in posix.listdir("/proc/self/fd"):
        try:
            if os.path.samestat(posix.fstat(int(name)), found):
                return True
        except OSError:
            continue
    return False
