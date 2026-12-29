"""The digest of what a stage is sent is the same for equal sets in each process, and another one for other values.

The module under test is `set_values.library()`.
"""

from __future__ import annotations

import json
import os
import pathlib
import subprocess
import sys
from typing import Any

import cloudpickle
import pytest

import set_values
from set_values import Color, Pairs, Point

HERE = pathlib.Path(__file__).resolve().parent
SEEDS = ["0", "1", "2", "3", "42", "1234"]


@pytest.fixture(scope="module")
def module() -> Any:
    return set_values.engine(set_values.library())


def test_each_process_gives_the_same_digest() -> None:
    code = "import sys; sys.path.insert(0, sys.argv[1]); import set_values; set_values.main(sys.argv[2])"
    runs = []
    for seed in SEEDS:
        env = {**os.environ, "PYTHONHASHSEED": seed}
        done = subprocess.run(
            [sys.executable, "-P", "-c", code, str(HERE), set_values.library()],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
        assert done.returncode == 0, done.stderr
        runs.append(json.loads(done.stdout))
    assert len({run["hash"] for run in runs}) == len(SEEDS), (
        "the processes did not hash texts in other ways"
    )
    first = runs[0]["digests"]
    assert set(first) == set(set_values.values())
    unsteady = sorted(
        {
            f"{name} ({how})"
            for run in runs[1:]
            for name, by in run["digests"].items()
            for how, digest in by.items()
            if digest != first[name][how]
        }
    )
    assert not unsteady, f"another digest in another process: {unsteady}"


def _in_two_orders(firsts: list[Any], seconds: list[Any]) -> tuple[Any, Any]:
    """A value of each list, which a set of both holds in the order in which they came in."""
    for first in firsts:
        for second in seconds:
            if first != second and list(set([first, second])) != list(set([second, first])):
                return first, second
    raise AssertionError("no two values that a set holds in either order")


def test_equal_sets_built_in_other_orders(module: Any) -> None:
    shared = tuple(["s", 1])
    numbers = range(60)
    a, b = _in_two_orders(
        [f"t{number}" for number in numbers], [f"t{number}" for number in numbers]
    )
    c, d = _in_two_orders(
        [(f"u{number}", number) for number in numbers], [(f"u{number}", 0) for number in numbers]
    )
    e, f = _in_two_orders(
        [frozenset({f"v{number}", number}) for number in numbers],
        [frozenset({f"v{number}"}) for number in numbers],
    )
    g, h = _in_two_orders(
        [(shared, f"w{number}") for number in numbers], [(shared, number) for number in numbers]
    )
    # One first value and 60 second ones leave about one hash seed in 60 with no pair, and the
    # test then ended before its first assertion (PYTHONHASHSEED=92 at 79069b2b865).
    _, holder = _in_two_orders([shared], [(shared, number) for number in range(400)])
    pairs = {
        "numbers": (set([1, 9]), set([9, 1])),
        "texts": (set([a, b]), set([b, a])),
        "tuples": (set([c, d]), set([d, c])),
        "frozensets": (frozenset([e, f]), frozenset([f, e])),
        "nested": (
            frozenset([frozenset([a, b]), (c, frozenset([1, 9]))]),
            frozenset([(c, frozenset([9, 1])), frozenset([b, a])]),
        ),
        "a member seen before": ([shared, set([g, h])], [shared, set([h, g])]),
        "a member that holds another": (set([shared, holder]), set([holder, shared])),
    }
    for name, (one, other) in pairs.items():
        assert one == other, name
        assert cloudpickle.dumps(one) != cloudpickle.dumps(other), (
            f"{name}: both pickles are the same"
        )
    differ = [
        name
        for name, (one, other) in pairs.items()
        if set_values.both(module, one) != set_values.both(module, other)
    ]
    assert not differ, f"equal sets that came in another order have other digests: {differ}"


def test_values_that_differ_have_other_digests(module: Any) -> None:
    one = tuple(["a", 1])
    copy = tuple(["a", 1])
    assert one == copy and one is not copy
    many = {f"m{i}" for i in range(2500)}
    pairs = {
        "{(1, 2), 3} and {(1, 3), 2}": ({(1, 2), 3}, {(1, 3), 2}),
        "a text and bytes": ({"a"}, {b"a"}),
        "1 and True": ({1}, {True}),
        "1 and 1.0": ({1}, {1.0}),
        "0.0 and -0.0": ({0.0}, {-0.0}),
        "a set and a frozenset": ({1, 2}, frozenset({1, 2})),
        "a set and a list": ({1, 2}, [1, 2]),
        "one member more": ({"a", "b"}, {"a", "b", "c"}),
        "one other member in batches": (many, (many - {"m7"}) | {"other"}),
        "nested frozensets": (
            frozenset({frozenset({1, 2}), frozenset({3})}),
            frozenset({frozenset({1}), frozenset({2, 3})}),
        ),
        "enum members": ({Color.RED, Color.GREEN}, {Color.RED, Color.BLUE}),
        "dataclasses": ({Point(1, "a"), Point(2, "b")}, {Point(1, "b"), Point(2, "a")}),
        "pydantic models": (Pairs(pairs={("a", 1), ("b", 2)}), Pairs(pairs={("a", 2), ("b", 1)})),
        "one object in two places of a list, and two equal ones": ([one, one], [one, copy]),
        "one object in two members, and two equal ones": (
            {(one, 1), (one, 2)},
            {(one, 1), (copy, 2)},
        ),
        "one object in a member and after the set, and two equal ones": (
            ({(one, 1), ("b", 2)}, one),
            ({(one, 1), ("b", 2)}, copy),
        ),
        "one object before the set and in a member, and two equal ones": (
            (one, {(one, 1), ("b", 2)}),
            (one, {(copy, 1), ("b", 2)}),
        ),
        "the order of a dictionary": ({"a": 1, "b": 2}, {"b": 2, "a": 1}),
        "the order of a dictionary with tuple keys": (
            {("a", 1): 1, ("b", 2): 2},
            {("b", 2): 2, ("a", 1): 1},
        ),
        "the order of a dictionary with frozenset keys": (
            {frozenset({"a"}): 1, frozenset({"b"}): 2},
            {frozenset({"b"}): 2, frozenset({"a"}): 1},
        ),
    }
    same = [
        name
        for name, (first, second) in pairs.items()
        if any(
            x[0] == y[0]
            for x, y in zip(
                set_values.both(module, first), set_values.both(module, second), strict=True
            )
        )
    ]
    assert not same, f"values that differ have the same digest: {same}"
