"""Whose C code the process has. Without the library, nobody hears what it opens by itself."""

from __future__ import annotations

import os
import sys
import types
from collections.abc import Callable, Mapping
from typing import Any

from incremental_watch._library import NO_LIBRARY
from incremental_watch._places import COMPILED, STANDARD_LIBRARY

# Without the code that a module can put there.
_names_in: Callable[[types.ModuleType], Mapping[str, Any]] = vars(types.ModuleType)[
    "__dict__"
].__get__
_looked_at: set[str] = set()
_owners: dict[str, None] = {}


def opens(library: str) -> None:
    """Code of the process opened this shared library by itself, as `ctypes` does."""
    _owners[os.path.basename(library)] = None


def unheard() -> str | None:
    """The packages with C code, without Python's own, in words for the user."""
    for name in [name for name in sys.modules.copy() if name not in _looked_at]:
        _looked_at.add(name)
        module: Any = sys.modules.get(name)
        is_module = issubclass(type(module), types.ModuleType)  # and does not only say so
        file = _names_in(module).get("__file__") if is_module else None
        if name.endswith("__mypyc"):  # a part of another package, under a name of its own
            continue
        if isinstance(file, str) and file.endswith(COMPILED) and not _is_of_python(file):
            _owners[name.partition(".")[0]] = None
        elif name in {"_dbm", "_gdbm"}:  # the only ones of Python's that open what a project names
            _owners["dbm"] = None
    if not _owners:
        return None
    names = ", ".join(sorted(_owners))
    return f"C code that was loaded can have read files, and {NO_LIBRARY}: {names}"


def _is_of_python(file: str) -> bool:
    return file.startswith(STANDARD_LIBRARY) and "-packages/" not in file
