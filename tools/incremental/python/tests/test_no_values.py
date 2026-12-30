"""No file that the module writes holds the value of a variable: no record, no layer, no note of an unchanged run."""

import importlib.util
import json
import os
import pathlib
import time
from collections.abc import Callable
from typing import Any

import pytest

VALUE = "q7Zk9XwPb2Lm-and-the-rest-of-a-password"
SECRET = {"variable": "A_PASSWORD"}
PARAM = {"own": ["param", "u"]}


@pytest.fixture(scope="module")
def module() -> Any:
    path = os.environ["INCREMENTAL_PYTHON_LIB"]
    spec = importlib.util.spec_from_file_location("incremental_python", path)
    assert spec is not None and spec.loader is not None
    found = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(found)
    return found


class Host:
    """One unit that read a variable, and whose answers rest on it too."""

    def __init__(self, root: pathlib.Path) -> None:
        self.root = root
        self.answered: list[tuple[Any, Any]] = []
        self.ran = 0

    def began(self, sink: Any) -> None:
        self.sink = sink

    def _answer(self, question: Any) -> Any:
        if "units" in question:
            return {"value": [{"unit": "u", "needs": []}], "rests_on": [SECRET], "complete": True}
        if "asks" in question:
            return {"value": {"asks": [PARAM, SECRET], "complete": True}}
        if "may_keep" in question:
            return "yes"
        text = f"it is {VALUE}"
        return {"answer": "a", "text": text, "rests_on": [SECRET], "complete": True}

    def answer(self, asked: list[Any], look: int | None, put: list[str] | None = None) -> list[Any]:
        answers = [self._answer(question) for question in asked]
        self.answered += zip(asked, answers, strict=True)
        return answers

    def run(self, units: Any) -> None:
        self.ran += 1
        (self.root / "out").write_text("made")
        time.sleep(0.05)  # the clock of the file system has to move after the last write
        ran = {"unit": "u", "ended": "done", "complete": True, "observed_by": "plug-in"}
        asked = [[PARAM, "a"], [SECRET, VALUE]]
        self.sink.say({"ran": {**ran, "asked": asked, "outputs": {"out": {"path": "out"}}}})
        self.sink.say({"done": units["id"]})


def _files(*places: pathlib.Path) -> dict[pathlib.Path, bytes]:
    found = [path for place in places for path in [place, *place.rglob("*")] if path.is_file()]
    return {path: path.read_bytes() for path in found}


@pytest.fixture
def run(
    module: Any, tmp_path: pathlib.Path, monkeypatch: pytest.MonkeyPatch
) -> Callable[..., Host]:
    monkeypatch.setenv("A_PASSWORD", VALUE)
    root = tmp_path / "root"
    root.mkdir()

    def one(**more: Any) -> Host:
        host = Host(root)
        module.settle(
            does_run=True, store=str(tmp_path / "store"), root=str(root), wanted=[], jobs=1,
            watch=False, given=["A_PASSWORD"], accepted=[], command=[], name="host", version="1",
            host=host, loaded=[], loaded_since=(0, time.time_ns()), **more,
        )  # fmt: skip
        return host

    return one


def test_no_file_holds_the_value(
    module: Any, tmp_path: pathlib.Path, run: Callable[..., Host]
) -> None:
    assert run().ran == 1
    kept = run()
    assert kept.ran == 0
    note = tmp_path / "unchanged.json"
    store, root = tmp_path / "store", tmp_path / "root"
    asked = {
        "same": [f"--password={VALUE}"], "store": str(store), "root": str(root), "wanted": [],
        "given": ["A_PASSWORD"], "accepted": [], "command": [], "name": "host", "version": "1",
        "takes": 1, "answers": kept.answered, "said": "nothing changed",
    }  # fmt: skip
    assert module.note_unchanged(str(note), asked, read=[SECRET], read_since=(0, time.time_ns()))
    files = _files(store, note)
    parts = {path.relative_to(tmp_path).parts[:2] for path in files}
    assert {("store", "records"), ("store", "layers"), ("unchanged.json",)} <= parts
    hidden = [path for path, held in files.items() if b"hmac:" in held]
    assert len({path.relative_to(tmp_path).parts[:2] for path in hidden}) == 3, hidden
    assert [path for path, held in files.items() if VALUE[:12].encode() in held] == []
    same = [f"--password={VALUE}"]
    assert module.unchanged_since(str(note), same) == "nothing changed"
    assert module.unchanged_since(str(note), ["--password=another"]) is None


def test_a_note_of_a_host_with_a_command_is_refused(module: Any, tmp_path: pathlib.Path) -> None:
    asked = {
        "same": [], "store": str(tmp_path), "root": str(tmp_path), "wanted": [], "given": [],
        "accepted": [], "command": ["tool", f"--password={VALUE}"], "name": "host", "version": "1",
        "takes": 1, "answers": [], "said": "",
    }  # fmt: skip
    (tmp_path / "scratch").mkdir()
    note = tmp_path / "unchanged.json"
    with pytest.raises(RuntimeError, match="its arguments") as refused:
        module.note_unchanged(str(note), asked, read=[], read_since=(0, time.time_ns()))
    assert VALUE not in str(refused.value) + json.dumps(refused.value.args)
    assert not note.exists()
