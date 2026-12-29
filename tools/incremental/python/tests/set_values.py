"""Values whose pickles hold sets, and their digests by `pickle_digests`, as a stage's process is sent them.

`main(library)` prints the digests of each of `values()` as JSON. The module has to be imported by its name, so that
cloudpickle sends `Color`, `Point` and `Pairs` by name, and `Shade` and `Spot` with their classes.
"""

from __future__ import annotations

import dataclasses
import enum
import gc
import importlib.util
import json
import os
import pathlib
import sys
import typing
from typing import Any

import cloudpickle
import loky
import loky.backend.reduction
import pydantic


class Color(enum.Enum):
    RED = 1
    GREEN = 2
    BLUE = 3


@dataclasses.dataclass(frozen=True)
class Point:
    x: int
    name: str


class Pairs(pydantic.BaseModel):
    pairs: set[tuple[str, int]]
    tags: frozenset[str] = frozenset()


def _by_value() -> tuple[type, type]:
    """An enum and a dataclass that cloudpickle sends with their classes, since no module holds them."""

    class Shade(enum.Enum):
        DARK = 1
        LIGHT = 2
        PALE = 3

    @dataclasses.dataclass(frozen=True)
    class Spot:
        x: int
        name: str

    return Shade, Spot


Shade, Spot = _by_value()


def values() -> dict[str, Any]:
    """Each kind of set, by name. Each call makes new objects."""
    shared = tuple(["s", 1])
    nested = frozenset(
        {frozenset({("a", frozenset({"b", "c"}))}), frozenset({("d", frozenset({"e", "f"}))})}
    )
    return {
        "texts": {f"t{i}" for i in range(40)},
        "frozenset of texts": frozenset(f"f{i}" for i in range(40)),
        "bytes": {f"b{i}".encode() for i in range(40)},
        "numbers": {1, 9, 17, -3, 2**70, 1.5, 0.25, 7.0},
        "None and bools": {None, True, False, "x", "y"},
        "names": {int, str, float, len, print, dict, list, tuple},
        "tuples": {(f"k{i}", i, b"v", None, True) for i in range(30)},
        "frozensets in a set": {frozenset({f"a{i}", f"b{i}", i}) for i in range(20)}
        | {frozenset()},
        "tuples with frozensets": {(frozenset({f"x{i}", f"y{i}"}), f"z{i}") for i in range(20)},
        "nested": nested,
        "dataclasses": {Point(i, f"p{i}") for i in range(20)},
        "enums": {Color.RED, Color.GREEN, Color.BLUE},
        "dataclasses sent by value": {Spot(i, f"q{i}") for i in range(20)},
        "enums sent by value": {Shade.DARK, Shade.LIGHT, Shade.PALE},
        "a mix": {
            "a",
            b"a",
            1,
            1.5,
            None,
            False,
            ("t", 1),
            frozenset({"x", "y"}),
            int,
            Color.RED,
            Point(3, "c"),
        },
        "members seen before, inside and after": (
            shared,
            {shared, (shared, 3), ("q", 4), ("r", shared)},
            shared,
        ),
        "a member that holds another": {shared, (shared, "u"), ((shared, "u"), "v"), ("w", "x")},
        "members in batches": {f"m{i}" for i in range(2500)},
        "tuples in batches": {(f"m{i}", i) for i in range(2500)},
        "dictionary with tuple and frozenset keys": {
            ("a", 1): frozenset({"x", "y"}),
            frozenset({"p", "q"}): {"r", "s"},
            "k": [frozenset({"u", "v"}), {("g", 1), ("h", 2)}],
        },
        "pydantic model": Pairs(
            pairs={(f"n{i}", i) for i in range(12)}, tags=frozenset({"one", "two", "three"})
        ),
        "pydantic models in a list": [
            Pairs(pairs={(f"n{i}", j) for i in range(4)}) for j in range(5)
        ],
    }


def is_named_here(name: str, address: int) -> bool:
    """Whether a class or a type alias of that name lies at that address of this process."""
    for one in gc.get_objects():
        if id(one) == address and isinstance(one, type):
            return f"{one.__module__}.{one.__qualname__}" == name
        if id(one) == address and isinstance(one, typing.TypeAliasType):
            return f"{one.__module__}.{one.__name__}" == name
    return False


def engine(library: str) -> Any:
    """The module `incremental_python` from the shared object at `library`."""
    name = "incremental_python"
    if name not in sys.modules:
        spec = importlib.util.spec_from_file_location(name, library)
        assert spec is not None and spec.loader is not None
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        sys.modules[name] = module
    return sys.modules[name]


def by_loky(value: object) -> bytes:
    """As a stage's process is sent `value`: by loky's pickler."""
    loky.set_loky_pickler()
    return bytes(loky.backend.reduction.dumps(value))


def library() -> str:
    """The built module: `INCREMENTAL_PYTHON_LIB`, else `libincremental_python.so` in `release` of `CARGO_TARGET_DIR`, or
    of the crate's `target`."""
    given = os.environ.get("INCREMENTAL_PYTHON_LIB")
    if given:
        return given
    target = pathlib.Path(
        os.environ.get("CARGO_TARGET_DIR") or pathlib.Path(__file__).resolve().parents[1] / "target"
    )
    return str(target / "release" / "libincremental_python.so")


def digests(module: Any, pickle: bytes) -> list[str]:
    """`pickle_digests` of `pickle`, as a stage's process would be sent it."""
    random = set(
        typing.cast("Any", cloudpickle.cloudpickle)._DYNAMIC_CLASS_TRACKER_BY_CLASS.values()
    )
    return list(module.pickle_digests(pickle, random=random, is_named=is_named_here, places=[]))


def both(module: Any, value: object) -> list[list[str]]:
    """The digests of `value` as cloudpickle and as loky's pickler write it."""
    return [digests(module, cloudpickle.dumps(value)), digests(module, by_loky(value))]


def main(library: str) -> None:
    """Prints the hash of a text in this process, and the digests of each of `values()`."""
    module = engine(library)
    found = {
        name: dict(zip(["cloudpickle", "loky"], both(module, value), strict=True))
        for name, value in values().items()
    }
    json.dump({"hash": hash("text"), "digests": found}, sys.stdout)
