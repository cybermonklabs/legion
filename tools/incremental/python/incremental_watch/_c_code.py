"""Whose C code the process has. In a stage nobody hears what this opens by itself, and in a load
only the library does."""

from __future__ import annotations

import sys
import types
from collections.abc import Callable, Iterable, Mapping
from typing import Any

from incremental_watch._places import COMPILED, STANDARD_LIBRARY

# Without the code that a module can put there.
_names_in: Callable[[types.ModuleType], Mapping[str, Any]] = vars(types.ModuleType)[
    "__dict__"
].__get__
_looked_at: set[str] = set()
_owners: dict[str, None] = {}
_OPEN_FILES = {"_dbm", "_gdbm"}  # the only ones of Python's that open what a project names


def package(name: str, file: object) -> str | None:
    """Whose this compiled module is, or None: it is Python's own, or a part of a package that is
    named for another one."""
    if name in _OPEN_FILES:
        return "dbm"
    if name.endswith("__mypyc") or not isinstance(file, str) or _is_of_python(file):
        return None
    return name.partition(".")[0]


def loaded(owner: str) -> None:
    """The process has C code of this package, or this shared library."""
    _owners[owner] = None


def unheard() -> str | None:
    """The packages with C code, without Python's own, in words for the user."""
    for name in [name for name in sys.modules.copy() if name not in _looked_at]:
        _looked_at.add(name)
        module: Any = sys.modules.get(name)
        is_module = issubclass(type(module), types.ModuleType)  # and does not only say so
        file = _names_in(module).get("__file__") if is_module else None
        is_compiled = isinstance(file, str) and file.endswith(COMPILED)
        if (is_compiled or name in _OPEN_FILES) and (owner := package(name, file)):
            loaded(owner)
    return said(_owners, "") if _owners else None


def unheard_in_forks(owners: Iterable[str]) -> str | None:
    """The same of the processes that a stage forked, without what `unheard` names already."""
    others = [owner for owner in owners if owner not in _owners]
    return said(others, " in a process that it forked") if others else None


def said(owners: Iterable[str], where: str) -> str:
    names = ", ".join(sorted(owners))
    return f"C code that was loaded{where} can have read files, and nobody hears it: {names}"


def _is_of_python(file: str) -> bool:
    return file.startswith(STANDARD_LIBRARY) and "-packages/" not in file
