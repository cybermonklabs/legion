"""Ctrl-C while the program that starts the units runs. That program has a session of its own, so only this process hears of it."""

import importlib.util
import os
import pathlib
import signal
import sys
import threading
import time
from typing import Any

import pytest

pytestmark = pytest.mark.skipif(sys.platform != "linux", reason="elsewhere nobody ends what left its session")

PROGRAM = """
says='echo $$ >> pids; exec sleep 600'
sh -c "$says" &
(trap '' INT TERM HUP; setsid sh -c "$says" &)
echo $$ >> pids
cat
"""


def _module() -> Any:
    path = os.environ["INCREMENTAL_PYTHON_LIB"]
    spec = importlib.util.spec_from_file_location("incremental_python", path)
    assert spec is not None and spec.loader is not None
    found = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(found)
    return found


class Host:
    """`u0` ends at once, and `u1` only where nobody interrupts it."""

    def __init__(self, root: pathlib.Path, *, interrupts: bool) -> None:
        self.root = root
        self.interrupts = interrupts
        self.ran: list[str] = []

    def began(self, sink: Any) -> None:
        self.sink = sink

    def answer(self, asked: list[Any], look: int | None) -> list[Any]:
        return [self._answer(question) for question in asked]

    def _answer(self, question: Any) -> Any:
        if "units" in question:
            return {"value": [{"unit": "u0"}, {"unit": "u1"}], "complete": True}
        return {"value": {}} if "asks" in question else "yes"

    def run(self, work: Any) -> None:
        for one in work["units"]:
            unit = one["unit"]
            self.ran.append(unit)
            if unit == "u1" and self.interrupts:
                threading.Thread(target=self._interrupt).start()
                return
            ran = {"unit": unit, "ended": "done", "complete": True, "observed_by": "plug-in"}
            self.sink.say({"ran": {**ran, "asked": [], "outputs": {}}})
        self.sink.say({"done": work["id"]})

    def _interrupt(self) -> None:
        until = time.monotonic() + 60
        while len(_pids(self.root)) < 3 and time.monotonic() < until:
            time.sleep(0.01)
        os.kill(os.getpid(), signal.SIGINT)


def _pids(root: pathlib.Path) -> list[int]:
    said = root / "pids"
    return [int(line) for line in said.read_text().split()] if said.exists() else []


def _is_there(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    return True


def _settle(root: pathlib.Path, host: Host, *, watch: bool) -> None:
    _module().settle(
        does_run=True, store=str(root.parent / "store"), root=str(root), wanted=[], jobs=1, watch=watch,
        given=["PATH"], accepted=["plug-in"], command=["sh", "-c", PROGRAM], name="host", version="1", host=host,
        loaded=[], loaded_since=(0, time.time_ns()),
    )  # fmt: skip


@pytest.mark.parametrize("watch", [False, True])
def test_ctrl_c_ends_all_that_the_program_started_and_a_unit_that_did_not_end_is_not_kept(
    watch: bool, tmp_path: pathlib.Path
) -> None:
    root = tmp_path / "root"
    root.mkdir()
    first = Host(root, interrupts=True)
    with pytest.raises(KeyboardInterrupt):
        _settle(root, first, watch=watch)
    pids = _pids(root)
    left = [pid for pid in pids if _is_there(pid)]
    for pid in left:
        os.kill(pid, signal.SIGKILL)
    assert len(pids) == 3 and left == [], "all of it is gone when the call comes back"
    assert first.ran == ["u0", "u1"]

    second = Host(root, interrupts=False)
    _settle(root, second, watch=watch)
    assert "u1" in second.ran, "nothing of it is kept"
