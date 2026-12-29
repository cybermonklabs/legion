"""What the load of a project read. The host is a small one: `host.py` imports the project, as a pipeline tool does."""

from __future__ import annotations

import json
import os
import pathlib
import subprocess
import sys
import textwrap

import pytest

HOST = """
import importlib, json, os, sys
import incremental_watch as watch

root, library = os.getcwd(), sys.argv[1] or None
sys.path[:0] = [root, os.path.join(root, "site-packages")]
sys.dont_write_bytecode = True

def load():
    watch.load_begins(root, until=__file__, own=[os.path.dirname(__file__)], library=library, scratch=sys.argv[2])
    try:
        import project
    finally:
        watch.load_is_over()
    os.path.exists("only the host asks for this.txt")
    return watch.questions()[0], watch.kept_by_a_library()

said = [load()]
for name, text in json.loads(sys.argv[3]).items():
    with open(name, "w") as file:
        file.write(text)
    for module in [name for name, held in sys.modules.items() if (getattr(held, "__file__", None) or "").startswith(root)]:
        if "site-packages" not in sys.modules[module].__file__:
            del sys.modules[module]
    said.append(load())
print(json.dumps([said, watch.load_missed()]))
"""


def load(
    root: pathlib.Path, *, then: dict[str, str] | None = None, library: str = ""
) -> tuple[list[tuple[dict[str, list[str]], list[str] | None]], list[str]]:
    """Loads the project, and once more after each change. For each load: what was read, by kind,
    and the library that kept the old value."""
    host = root.parent / "host/host.py"
    host.parent.mkdir(exist_ok=True)
    host.write_text(textwrap.dedent(HOST))
    done = subprocess.run(
        [sys.executable, str(host), library, str(root.parent / "scratch"), json.dumps(then or {})],
        cwd=root,
        env={**os.environ, "PYTHONPATH": os.pathsep.join(sys.path)},
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    loads, missed = json.loads(done.stdout)
    found = []
    for asked, kept in loads:
        kinds: dict[str, list[str]] = {}
        for one in asked:
            ((kind, path),) = one.items()
            if "project." not in path and "own." not in path:  # the import of the project itself
                kinds.setdefault(kind, []).append(path)
        found.append((kinds, kept))
    return found, missed


@pytest.fixture
def root(tmp_path: pathlib.Path) -> pathlib.Path:
    made = tmp_path / "project"
    (made / "site-packages").mkdir(parents=True)
    (made / "data.txt").write_text("old")
    return made


@pytest.mark.parametrize(
    ("line", "kinds"),
    [
        ("open('data.txt').read()", {"file": ["data.txt"]}),
        ("os.listdir('sub')", {"dir": ["sub"]}),
        ("os.path.exists('maybe.txt')", {"link": ["maybe.txt"]}),
        ("os.path.getsize('data.txt')", {"file": ["data.txt"]}),
        ("os.stat('data.txt')", {"file": ["data.txt"]}),
        ("os.access('data.txt', os.R_OK)", {"link": ["data.txt"]}),
        ("open('/etc/hostname').read()", {}),
    ],
)
def test_what_the_load_read(root: pathlib.Path, line: str, kinds: dict[str, list[str]]) -> None:
    (root / "sub").mkdir()
    (root / "project.py").write_text(f"import os\n{line}\n")
    ((found, _),), _ = load(root)
    if "." in found.get("dir", []):  # Python looks for modules there
        found["dir"].remove(".")
    assert {kind: paths for kind, paths in found.items() if paths} == kinds


def test_what_an_installed_library_is_made_of_does_not_count(root: pathlib.Path) -> None:
    (root / "site-packages/lib.py").write_text("open(__file__).read()\n")
    (root / "project.py").write_text("import lib\n")
    ((found, _),), _ = load(root)
    assert "file" not in found


def test_a_library_that_keeps_what_it_read_is_named(root: pathlib.Path) -> None:
    (root / "site-packages/lib.py").write_text("TEXT = open('data.txt').read()\n")
    (root / "project.py").write_text("import lib\n")
    (first, second), _ = load(root, then={"data.txt": "new one"})
    assert first[0]["file"] == ["data.txt"]
    assert first[1] is None
    assert second[1] == [str(root / "site-packages/lib.py"), "data.txt"]


def test_a_library_that_keeps_where_a_link_points_is_named(root: pathlib.Path) -> None:
    (root / "link").symlink_to("data.txt")
    (root / "site-packages/lib.py").write_text("import os\nPOINTS = os.readlink('link')\n")
    again = "import os, lib\nos.unlink('link')\nos.symlink('./data.txt', 'link')\n"
    (root / "project.py").write_text("import lib\n")
    (_, second), _ = load(root, then={"project.py": again})
    assert second[1] == [str(root / "site-packages/lib.py"), "link"]


def test_a_library_that_reads_again_keeps_nothing(root: pathlib.Path) -> None:
    (root / "site-packages/lib.py").write_text("def text():\n    return open('data.txt').read()\n")
    (root / "project.py").write_text("import lib\nlib.text()\n")
    (_, second), _ = load(root, then={"data.txt": "new one"})
    assert second[1] is None
    assert second[0]["file"] == ["data.txt"]


def test_what_the_project_no_longer_reads_is_kept_by_nobody(root: pathlib.Path) -> None:
    (root / "project.py").write_text("open('data.txt').read()\n")
    (_, second), _ = load(root, then={"project.py": "import os\nos.truncate('data.txt', 1)\n"})
    assert second[1] is None


def test_without_the_library_the_c_code_of_the_load_is_said(root: pathlib.Path) -> None:
    (root / "project.py").write_text("")
    assert load(root)[1] == ["nobody watched the C code of the load"]


def test_a_module_that_is_missing_counts_where_python_knows_the_names(root: pathlib.Path) -> None:
    """Python lists a directory once in a process, and this one before the load began."""
    (root / "warm.py").write_text("")
    (root / "project.py").write_text("try:\n    import optional\nexcept ImportError:\n    pass\n")
    program = """
        import os, sys, incremental_watch as watch
        sys.path.insert(0, os.getcwd())
        import warm
        watch.load_begins(os.getcwd(), until=__file__)
        import project
        watch.load_is_over()
        print({"dir": "."} in watch.questions()[0])
    """
    assert in_a_process(root, program) == "True\n"


def test_what_stands_for_a_look_in_the_load_is_said(root: pathlib.Path) -> None:
    (root / "project.py").write_text("import os\nos.stat = lambda path: None\n")
    program = """
        import os, sys, incremental_watch as watch
        sys.path.insert(0, os.getcwd())
        watch.load_begins(os.getcwd(), until=__file__)
        import project
        watch.load_is_over()
        print([said for said in watch.load_missed() if "os.stat" in said] != [])
    """
    assert in_a_process(root, program) == "True\n"


def in_a_process(root: pathlib.Path, program: str) -> str:
    host = root.parent / "small_host.py"
    host.write_text(textwrap.dedent(program))
    done = subprocess.run(
        [sys.executable, str(host)],
        cwd=root,
        env={**os.environ, "PYTHONPATH": os.pathsep.join(sys.path)},
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    return done.stdout
