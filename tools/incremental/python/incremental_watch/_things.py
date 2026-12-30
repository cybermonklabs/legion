"""The names and the things that somebody can get at in modules, to be compared with a later state.

By their addresses: none of the project's own code runs for that.
"""

from __future__ import annotations

import collections
import contextvars
import functools
import gc
import logging
import re
import time
import types
import weakref
import zlib
from collections.abc import Callable, Iterable, Mapping
from typing import Any

type Space = Mapping[Any, Any]
# A name, in the module at this address.
type Name = tuple[int, str]

# From so many things on nobody compares, nor what is in arrays of more bytes than these in all.
_MOST = 200_000
_MOST_BYTES = 1 << 26
# As `id`, of which Python tells each audit hook.
address: Callable[[object], int] = object.__hash__
# Of a class, without the code that its own class can put there.
module_of: Callable[[type], object] = type.__dict__["__module__"].__get__
names_of: Callable[[type], Mapping[str, Any]] = type.__dict__["__dict__"].__get__
_all_of: Callable[[type], tuple[type, ...]] = type.__dict__["__mro__"].__get__
names_in: Callable[[types.ModuleType], Space] = vars(types.ModuleType)["__dict__"].__get__
CACHED = type(functools.lru_cache(lambda: None))
_LEAVES = {
    *(str, bytes, int, float, bool, type(None), re.Pattern, types.CodeType),
    *(types.BuiltinFunctionType, types.GetSetDescriptorType, types.MemberDescriptorType),
}
_MANY = {list, tuple, dict, set, frozenset, collections.deque}
_NOTHING = (None,)  # what a thing holds that leads to no other one
_LEADS_ON = 1 << 14  # `Py_TPFLAGS_HAVE_GC`


class TooMuchError(Exception):
    pass


class Things:
    """The names and the things to which somebody can get, as they are now. `is_followed` says of a
    class by its module whether a stage can leave something in it."""

    def __init__(self, is_followed: Callable[[object], bool]) -> None:
        self._is_followed = is_followed
        self.names: dict[Name, int] = {}  # the address of the value, of each that has one
        self.holds: dict[int, object] = {}  # what is in each thing that can change in its place
        self.modules: list[types.ModuleType] = []  # those in things; nobody follows them here
        self.cached: dict[int, int] = {}  # of each function that keeps its answers: its code
        self.others: list[Any] | None = None  # if somebody asks: each that is no list or the like
        self._pinned: list[object] = []  # while it is here, nothing else gets its address
        self._count = self._size = 0

    def look_at(self, space: Space, names: Iterable[str]) -> list[tuple[str, types.ModuleType]]:
        """Gives the modules among them, which nobody follows here."""
        where, modules, more = address(space), list[tuple[str, types.ModuleType]](), list[Any]()
        for name in names:
            if (value := space.get(name, self)) is self or (key := (where, name)) in self.names:
                continue
            self.names[key] = at = address(value)
            if type(value) is types.FunctionType and not (
                value.__defaults__ or value.__closure__ or value.__kwdefaults__ or value.__dict__
            ):
                self.holds.setdefault(at, _NOTHING)
            elif issubclass(type(value), types.ModuleType):
                modules.append((name, value))
            else:
                more.append(value)
        if more:
            self.follow(more)
        return modules

    def follow(self, left: list[Any]) -> None:
        while left:
            more = list[Any]()
            for value in left:
                kind, at = type(value), address(value)
                if kind is str or kind is bytes:
                    self._pin(value, len(value))
                elif kind in _LEAVES:
                    self._pinned.append(value)
                elif at not in self.holds:
                    content = None
                    if kind in _MANY:
                        found = self._in_many(value, kind)
                    else:
                        if self.others is not None:
                            self.others.append(value)
                        content, found = self._content(value, kind), self._held_by(value, kind)
                    self.holds[at] = (content, *map(address, found))
                    more += found
                    self._count += len(found)
            if self._count > _MOST:
                raise TooMuchError
            left = more

    def _pin(self, value: Any, size: int) -> None:
        if self._size + size > _MOST_BYTES:
            self.holds[address(value)] = hash(value)
        else:
            self._size += size
            self._pinned.append(value)

    def _in_many(self, value: Any, kind: type) -> list[Any]:
        if len(value) > _MOST:
            raise TooMuchError
        if kind is dict and ("__builtins__" in value or "__build_class__" in value):
            return []  # the names of a module
        # `gc.get_referents` would tell each audit hook.
        return [*value, *value.values()] if kind is dict else list(value)

    def _held_by(self, value: Any, kind: type) -> list[Any]:
        if kind is types.FunctionType:
            named = value.__kwdefaults__
            own = [*(value.__defaults__ or ()), *(value.__closure__ or ())]
            return [*own, *(named.values() if named else ()), *value.__dict__.values()]
        if issubclass(kind, types.ModuleType):
            self.modules.append(value)
            return []
        if issubclass(kind, logging.Filterer):
            return []  # it leads to all others, and changes with each message
        if issubclass(kind, type):
            if not self._is_followed(module_of(value)):
                return []
            bases = [one for one in _all_of(value) if one is not value]
            named = list(names_of(value).items())
            return [*bases, *(one for name, one in named if not str(name).startswith("__"))]
        if kind is CACHED:
            code = getattr(vars(value).get("__wrapped__"), "__code__", None)
            self.cached[address(value)] = address(code)
            return list(vars(value).values())
        if kind is contextvars.ContextVar:
            return [value.get(None)]
        if issubclass(kind, weakref.ref):
            return [weakref.ref.__call__(value)]
        if kind.__flags__ & _LEADS_ON:
            return gc.get_referents(value)
        base = _of_kind(kind, "base")  # the array of which another one shows a part
        return [base.__get__(value)] if type(base) is types.GetSetDescriptorType else []

    def _content(self, value: Any, kind: type) -> object:
        if kind is CACHED:
            return CACHED.cache_info(value).misses
        if type(_of_kind(kind, "__buffer__")) is not types.WrapperDescriptorType:
            if not kind.__flags__ & _LEADS_ON:
                self._pinned.append(value)
            return None
        try:
            view = memoryview(value)
        except (TypeError, ValueError, BufferError):
            return None
        self._size += view.nbytes
        if self._size > _MOST_BYTES:
            return time.time_ns()
        return zlib.crc32(view if view.c_contiguous else view.tobytes())

    def changed_since(self, before: Things) -> tuple[set[Name], set[int]]:
        """The names with another value, and the things that hold something else. What is new is
        in one of those."""
        names = {name for name, at in self.names.items() if before.names.get(name) != at}
        names |= before.names.keys() - self.names.keys()
        return names, {at for at, held in self.holds.items() if before.holds.get(at, held) != held}


def _of_kind(kind: type, name: str) -> Any:
    return next((names_of(one)[name] for one in _all_of(kind) if name in names_of(one)), None)


def all_in(space: Space) -> list[str]:
    return [name for name in list(space) if not str(name).startswith("__")]


def state(space: Space) -> object:
    """All that the names of one module or class lead to, to be compared with a later state. Of the
    classes only its own ones are followed."""
    things = Things(lambda module: module == space.get("__module__", space.get("__name__")))
    try:
        things.look_at(space, all_in(space))
    except TooMuchError:
        return time.time_ns()
    return {name: at for (_, name), at in things.names.items()}, things.holds
