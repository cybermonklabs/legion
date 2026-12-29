"""Whether a stage left something in its process that a later one can find.

A module can keep what it read for the first stage, such as a table that is loaded once. So the
objects that modules lead to are compared by their addresses. None of their own code runs for that.
"""

from __future__ import annotations

import contextvars
import functools
import gc
import logging
import os
import re
import sys
import time
import types
import zlib
from collections.abc import Callable, Mapping
from typing import Any

type _Space = Mapping[Any, Any]

# From so many objects on, or for so many bytes in one, nobody compares: it counts as changed.
_MOST = 200_000
_MOST_BYTES = 1 << 20
# As `id`, of which Python tells each audit hook.
_address: Callable[[object], int] = object.__hash__
_CACHED = type(functools.lru_cache(lambda: None))
_LEAVES = {
    *(str, bytes, int, float, bool, type(None), re.Pattern, types.ModuleType, types.CodeType),
    *(types.BuiltinFunctionType, types.GetSetDescriptorType, types.MemberDescriptorType),
}
_LEADS_ON = 1 << 14  # `Py_TPFLAGS_HAVE_GC`


class Kept:
    """`is_of_project` says of a source file whether it is the project's own."""

    def __init__(self, is_of_project: Callable[[str], bool]) -> None:
        self._is_of_project = is_of_project
        self._modules: dict[int, _Space] = {}
        self._imported = 0
        self._before: dict[int, list[int]] | None = {}
        self._seen = set[int]()
        self._libraries: dict[int, tuple[_Space, list[int]]] = {}

    def begin(self) -> None:
        """A stage begins. What was imported since the last one is not of this stage."""
        spaces = self._spaces()
        if self._before is not None and not spaces.keys() <= self._before.keys():
            new = {at: space for at, space in spaces.items() if at not in self._before}
            self._before |= self._states(new)
            self._forget_too_much()

    def asked_by(self, frame: types.FrameType | None, own: tuple[str, ...]) -> None:
        """A library that looks at a file can keep it too: those on the way to the look count."""
        while frame is not None and not (name := frame.f_code.co_filename).startswith(own):
            space = frame.f_globals
            if _address(space) not in self._libraries and not self._is_of_project(name):
                self._libraries[_address(space)] = space, _state(space, set())
            frame = frame.f_back

    def is_something(self) -> bool:
        """Whether a module holds something else than when this was asked last."""
        before, libraries = self._before, self._libraries
        if before is None:
            return True
        self._libraries = {
            at: (space, _state(space, set())) for at, (space, _) in libraries.items()
        }
        spaces, self._seen = self._spaces(), set()
        # In the order of the last time, since each thing is listed where it is found first.
        self._before = self._states({at: spaces[at] for at in {**before, **spaces} if at in spaces})
        is_changed = self._before != before or self._libraries != libraries
        self._forget_too_much()
        return is_changed or self._before is None

    def _states(self, spaces: Mapping[int, _Space]) -> dict[int, list[int]]:
        return {at: _state(space, self._seen) for at, space in spaces.items()}

    def _forget_too_much(self) -> None:
        if len(self._seen) >= _MOST:
            self._before = None
            self._seen.clear()

    def _spaces(self) -> dict[int, _Space]:
        """The names of the project's modules, and what else is the same one in each stage."""
        if self._imported != len(sys.modules):
            self._imported = len(sys.modules)
            self._modules = {
                _address(module): vars(module)
                for module in list(sys.modules.values())
                if (file := getattr(module, "__file__", None)) and self._is_of_project(file)
            }
        # cloudpickle knows a class again that it sent without its module. It must not live longer
        # for being looked at.
        pickles = sys.modules.get("cloudpickle.cloudpickle")
        sent: Mapping[Any, type] = getattr(pickles, "_DYNAMIC_CLASS_TRACKER_BY_ID", {})
        variables = getattr(os.environ, "_data", {})
        return {
            0: variables,
            **self._modules,
            **{_address(one): vars(one) for one in sent.values()},
        }


def _state(space: _Space, seen: set[int]) -> list[int]:
    """The addresses of all that it leads to and that is not in `seen` yet. They have one order as
    long as nothing changes."""
    module = space.get("__name__")
    found = list[int]()
    left = _named(space)
    while left and len(seen) < _MOST:
        found += map(_address, left)
        leads_on, more = list[Any](), list[Any]()
        for value in left:
            kind = type(value)
            if kind in _LEAVES or _address(value) in seen:
                continue
            if issubclass(kind, type) and value.__module__ != module:
                continue  # it is followed where it is from
            seen.add(_address(value))
            if issubclass(kind, type):
                more += _named(vars(value))
            elif kind is dict and ("__builtins__" in value or "__build_class__" in value):
                pass  # the names of a module, to which each of its functions leads
            elif issubclass(kind, logging.Filterer):
                pass  # it leads to all others, and changes with each message
            elif kind is _CACHED:
                found.append(value.cache_info().misses)
            elif kind is contextvars.ContextVar:
                more.append(value.get(None))
            elif kind.__flags__ & _LEADS_ON:
                leads_on.append(value)
            else:
                found.append(_content(value))
        left = [*gc.get_referents(*leads_on), *more]
    return found


def _named(space: _Space) -> list[Any]:
    return [value for name, value in list(space.items()) if name[:2] != "__"]


def _content(value: Any) -> int:
    """An array can be filled in its place."""
    try:
        view = memoryview(value)
    except TypeError:
        return 0
    return zlib.crc32(view.cast("B")) if view.nbytes < _MOST_BYTES else time.time_ns()
