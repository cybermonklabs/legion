"""A host that is handed more units than it runs at once, and whose units take turns (`take_turns`).

The engine lets nobody wait any more for a unit that runs much longer than the last time, 10 seconds at least. A unit
that this host keeps waiting for its place does not run yet, and the host says when it does.
"""

import concurrent.futures
import pathlib
import queue
import re
import shutil
import threading
import time
from typing import Any

import pytest
from test_host_later import _module

BESIDE = [f"q{number}" for number in range(6)]
"""These disturb nobody."""

CLOCK_OF_FILES = 5
"""CLOCK_REALTIME_COARSE, for which `time` has no name."""


class Places:
    """Runs so many units at once and keeps the others waiting. Each unit of `meet` changes `r/x` and looks there."""

    def __init__(
        self,
        places: int,
        beside: list[str],
        meet: list[str],
        beside_s: float,
        meet_s: float,
        *,
        first_s: float | None = None,
        says_ms: int | None = None,
        fails: bool = False,
    ) -> None:
        """`most` is how many of `meet` ran at once at most. `first_s` is how long the first unit takes, `says_ms` how long each says that it took, and none ends well with `fails`."""
        self.first_s, self.says_ms, self.fails = first_s, says_ms, fails
        self.meet, self.units = meet, beside + meet
        self.beside_s, self.meet_s = beside_s, meet_s
        self.ran: list[str] = []
        self.runs, self.most = 0, 0
        self.lock = threading.Lock()
        self.waiting: queue.Queue[Any] = queue.Queue()
        self.places = places

    def began(self, sink: Any) -> None:
        self.sink = sink
        for _ in range(self.places):
            threading.Thread(target=self._work, daemon=True).start()

    def answer(self, asked: list[Any], look: int | None) -> list[Any]:
        return [self._answer(question) for question in asked]

    def _answer(self, question: Any) -> Any:
        if "units" in question:
            return {"value": [{"unit": unit} for unit in self.units], "complete": True}
        return {"value": {}} if "asks" in question else "yes"

    def run(self, work: Any) -> None:
        self.waiting.put(work)

    def _work(self) -> None:
        while True:
            work = self.waiting.get()
            for one in work["units"]:
                unit = one["unit"]
                self.sink.say({"begins": unit})
                meets = unit in self.meet
                took_s = self.meet_s if meets else self.beside_s
                with self.lock:
                    if self.first_s is not None:
                        took_s, self.first_s = self.first_s, None
                    self.runs += meets
                    self.most = max(self.most, self.runs)
                time.sleep(took_s)
                with self.lock:
                    self.runs -= meets
                    self.ran.append(unit)
                own = {"changed": ["r/x"], "seen": ["r/x"]} if meets else {"changed": [], "seen": []}
                took_ms = round(took_s * 1000) if self.says_ms is None else self.says_ms
                ended = "failed" if self.fails else "done"
                ran = {"unit": unit, "ended": ended, "took_ms": took_ms, "observed_by": "plug-in"}
                # Those beside have no record that can be used, so they run each time.
                self.sink.say({"ran": {**ran, "complete": meets, "asked": [], "outputs": {}, "own": own}})
            self.sink.say({"done": work["id"]})


def _run(root: pathlib.Path, host: Any, take_turns: int | None) -> None:
    root.mkdir(exist_ok=True)
    more = {} if take_turns is None else {"take_turns": take_turns}
    _module().settle(
        does_run=True, store=str(root.parent / "store"), root=str(root), wanted=[], jobs=1_000_000, watch=False,
        given=[], accepted=[], command=[], name="host", version="1", host=host, loaded=[],
        loaded_since=(0, time.time_ns()), **more,
    )  # fmt: skip


def _ran_of_two(root: pathlib.Path, take_turns: int | None, beside_s: float = 0.05) -> bool:
    """Whether the two that meet ran, on the one place of a host that is handed six others first."""
    host = Places(1, BESIDE, ["a", "b"], beside_s, 0.05)
    _run(root, host, take_turns)
    assert set(BESIDE) <= set(host.ran)
    assert {"a", "b"} & set(host.ran) in ({"a", "b"}, set()), host.ran
    return "a" in host.ran


@pytest.mark.parametrize("take_turns", [None, 0])
def test_units_that_met_start_again_each_time_where_the_host_asks_for_no_turns(
    take_turns: int | None, tmp_path: pathlib.Path
) -> None:
    assert [_ran_of_two(tmp_path / "root", take_turns) for _ in range(4)] == [True] * 4


def test_a_unit_that_waits_for_its_place_does_not_count_as_one_that_runs_long(
    tmp_path: pathlib.Path, caplog: pytest.LogCaptureFixture
) -> None:
    assert [_ran_of_two(tmp_path / "root", None) for _ in range(2)] == [True] * 2
    assert _ran_of_two(tmp_path / "root", 1, 2), "both start again, in turn, and `a` only after 12 s"
    assert "nobody waits any more" not in caplog.text
    assert not _ran_of_two(tmp_path / "root", 1), "and rest"


def test_small_units_all_have_their_turn_in_one_run(tmp_path: pathlib.Path, caplog: pytest.LogCaptureFixture) -> None:
    """Twelve units of 0.5 s take 3 s on two places, and 6 s in turn. That is less than a minute more, so all rest after one run."""
    meet = [f"u{number}" for number in range(12)]
    ran = []
    for take_turns in (2, 2, 2, 2):
        host = Places(2, [], meet, 0, 0.5)
        _run(tmp_path / "root", host, take_turns)
        ran.append(len(host.ran))
    assert ran == [12, 12, 12, 0], "at once, once more at once, in turn"
    assert "nobody waits any more" not in caplog.text
    [said] = re.findall(r".*take turns in this run.*", caplog.text)
    assert "one of them changes r/x while another one looks there. " in said
    assert "declare it" in said


def test_the_turns_may_take_a_minute_more_or_as_long_as_the_units_take_on_the_places_of_the_host(
    tmp_path: pathlib.Path, caplog: pytest.LogCaptureFixture
) -> None:
    """Eight units took 25 s each when they ran last, as they say. That is 25 s on eight places and 100 s on two. Now the first
    one takes 62 s, so on eight places nobody waits after it, and on two the others still take turns."""
    meet = [f"u{number}" for number in range(8)]

    def runs(places: int) -> Places:
        for first_s in (0.5, 0.5, 62):
            host = Places(places, [], meet, 0, 0.5, first_s=first_s, says_ms=25_000)
            _run(tmp_path / str(places) / "root", host, None if first_s < 1 else places)
        return host

    (tmp_path / "2").mkdir()
    (tmp_path / "8").mkdir()
    with concurrent.futures.ThreadPoolExecutor() as both:
        two, eight = both.map(runs, (2, 8))
    assert (sorted(two.ran), sorted(eight.ran)) == (meet, meet)
    assert two.most == 1
    assert eight.most > 1
    [longer] = re.findall(r"nobody waits any more in this run: that made it ([0-9.]+) s longer", caplog.text)
    assert 62 <= float(longer) < 70


def test_who_waits_for_a_unit_that_fails_starts_at_once(tmp_path: pathlib.Path) -> None:
    assert [_ran_of_two(tmp_path / "root", None) for _ in range(2)] == [True] * 2
    host = Places(8, BESIDE, ["a", "b"], 0.05, 0.5, fails=True)
    began = time.monotonic()
    _run(tmp_path / "root", host, 8)
    assert (sorted(host.ran), host.most) == (["a", "b", *BESIDE], 1)
    assert time.monotonic() - began < 5


class ListEachOther:
    """`one` and `two` each give a directory anew and list the one of the other, as the stages of a pipeline can. No unit
    says that it changed anything: the engine finds that what one asked changed while it ran, and that the other one makes
    it."""

    def __init__(self, root: pathlib.Path) -> None:
        self.root = root
        self.ran: list[str] = []

    def began(self, sink: Any) -> None:
        self.sink = sink

    def answer(self, asked: list[Any], look: int | None) -> list[Any]:
        return [self._answer(question) for question in asked]

    def _answer(self, question: Any) -> Any:
        if "units" in question:
            return {"value": [{"unit": "one"}, {"unit": "two"}], "complete": True}
        return {"value": {}} if "asks" in question else "yes"

    def run(self, work: Any) -> None:
        threading.Thread(target=self._work, args=(work,), daemon=True).start()

    def _work(self, work: Any) -> None:
        for one in work["units"]:
            unit = one["unit"]
            other = {"one": "two", "two": "one"}[unit]
            self.ran.append(unit)
            shutil.rmtree(self.root / unit, ignore_errors=True)
            time.sleep(0.3)
            names = sorted(path.name for path in (self.root / other).glob("*"))
            time.sleep(0.3)
            (self.root / unit).mkdir()
            (self.root / unit / "listed.txt").write_text(",".join(names))
            # Until the clock of files has gone on, nobody can tell this from what comes after the end.
            wrote = time.time_ns()
            while time.clock_gettime_ns(CLOCK_OF_FILES) <= wrote:
                time.sleep(0.0005)
            ran = {"unit": unit, "ended": "done", "complete": True, "observed_by": "plug-in"}
            self.sink.say({"ran": {**ran, "asked": [{"dir": other}], "outputs": {"it": {"path": unit}}}})
        self.sink.say({"done": work["id"]})


def test_units_that_list_what_the_other_one_makes_rest_after_they_took_turns(tmp_path: pathlib.Path) -> None:
    root = tmp_path / "root"
    starts = []
    for take_turns in (0, 0, 0, 2, 2, 2):
        host = ListEachOther(root)
        _run(root, host, take_turns)
        starts.append(sorted(host.ran))
        time.sleep(0.1)
    assert starts[:4] == [["one", "two"]] * 4
    # The one that started last was decided before the other one ran, so by its answers of then the listing changed. It runs once more.
    assert [len(ran) for ran in starts[4:]] == [1, 0]
    assert [(root / unit / "listed.txt").read_text() for unit in ("one", "two")] == ["listed.txt"] * 2
