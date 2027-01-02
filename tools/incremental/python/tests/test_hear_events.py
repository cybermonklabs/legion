"""A hook that hears only the events of Python that it asks for, and what the watch costs a host that no load goes on in.

A host calls `id` and looks at paths hundreds of thousands of times. Each test has a program of its own, since a hook is for
good.
"""

from __future__ import annotations

import json
import os
import pathlib
import re
import struct
import subprocess
import sys
import textwrap
import time
from typing import Any

import incremental_python
import pytest


def runs(program: str, cwd: pathlib.Path) -> str:
    done = subprocess.run(
        [sys.executable, "-c", textwrap.dedent(program)], cwd=cwd, capture_output=True, text=True
    )
    assert not done.returncode, done.stderr
    return done.stdout


def test_the_events_that_were_asked_for_are_told_as_python_tells_them(tmp_path: pathlib.Path) -> None:
    said = runs(
        """
        import os, sys
        from incremental_python import hear_events

        ours, pythons, every = [], [], set()
        names = {"open", "os.listdir", "os.rename", "import", "a name of its own"}
        hear_events(lambda *event: ours.append(event), names)

        def hears(event, args):
            every.add(event)
            if event in names:
                pythons.append((event, args))

        sys.addaudithook(hears)
        with open("one", "w"):
            pass
        os.rename("one", os.fsencode("two"))
        os.listdir()
        import colorsys
        sys.audit("a name of its own", 1, None)
        sys.audit("another name")
        id(ours)
        assert ours == pythons and {name for name, _ in ours} == names, (ours, pythons)
        assert all(type(name) is str and type(args) is tuple for name, args in ours)
        assert {"builtins.id", "another name"} < every, "the control"
        print("done")
        """,
        tmp_path,
    )
    assert said == "done\n"


def test_what_it_raises_the_call_raises(tmp_path: pathlib.Path) -> None:
    said = runs(
        """
        import os
        from incremental_python import hear_events

        class No(Exception): ...

        def refuses(event, args):
            raise No(event, *args)

        hear_events(refuses, {"os.listdir"})
        try:
            os.listdir(".")
        except No as error:
            print(error.args)
        os.scandir(".").close()
        """,
        tmp_path,
    )
    assert said == "('os.listdir', '.')\n"


def test_a_trace_function_hears_nothing_of_it(tmp_path: pathlib.Path) -> None:
    said = runs(
        """
        import os, sys
        from incremental_python import hear_events

        heard, traced = [], []

        def hears(event, args):
            heard.append(event)

        def asks():
            os.listdir(".")

        hear_events(hears, {"os.listdir"})
        for way in (sys.settrace, sys.setprofile):
            way(lambda frame, event, given: traced.append(frame.f_code.co_name))
            asks()
            way(None)
        print(heard, "asks" in traced, "hears" in traced)
        """,
        tmp_path,
    )
    assert said == "['os.listdir', 'os.listdir'] True False\n"


def test_another_interpreter_of_the_process_is_not_heard(tmp_path: pathlib.Path) -> None:
    said = runs(
        """
        import os
        import _interpreters
        from incremental_python import hear_events

        heard = []
        hear_events(lambda event, args: heard.append(args), {"os.listdir"})
        other = _interpreters.create()
        failed = _interpreters.exec(other, "import os; os.listdir('/')")
        assert failed is None, failed
        _interpreters.destroy(other)
        os.listdir(".")
        print(heard)
        """,
        tmp_path,
    )
    assert said == "[('.',)]\n"


def test_the_watch_is_called_for_no_event_that_it_does_not_hear(tmp_path: pathlib.Path) -> None:
    said = runs(
        """
        import os
        import incremental_python
        from incremental_watch import _hooks

        called, real = [], _hooks._hear

        def hears(event, args):
            called.append(event)
            real(event, args)

        _hooks._hear = hears
        _hooks.install(())
        for _ in range(100):
            id(called)
        os.listdir(".")
        print({*called} - _hooks._HEARD, "os.listdir" in called)
        """,
        tmp_path,
    )
    assert said == "set() True\n"


def test_the_watch_hears_without_the_module_and_loads_it_for_nobody(tmp_path: pathlib.Path) -> None:
    """A process of stages has no module of the engine, and each stage would use its file."""
    (tmp_path / "words.txt").write_text("")
    said = runs(
        """
        import importlib.util, os, sys
        import incremental_watch as watch

        watch.load_begins(os.getcwd(), until="/nowhere/host.py")
        open("words.txt").close()
        watch.load_is_over()
        print(watch.questions()[0], "incremental_python" in sys.modules)
        assert importlib.util.find_spec("incremental_python") is not None, "the control"
        """,
        tmp_path,
    )
    assert said == "[{'file': 'words.txt'}] False\n"


@pytest.mark.parametrize("look", ["stat", "lstat", "access", "readlink"])
def test_after_a_load_a_look_is_no_more_than_pythons_own(tmp_path: pathlib.Path, look: str) -> None:
    """One function more is called while nobody is told; while a load goes on, the look is heard."""
    (tmp_path / "link").symlink_to("nowhere")
    (tmp_path / "file").write_text("")
    said = runs(
        f"""
        import os, sys
        import incremental_watch as watch

        def calls():
            names = []
            sys.setprofile(lambda frame, event, given: names.append(frame.f_code.co_name) if event == "call" else None)
            os.{look}("{"link" if look == "readlink" else "file"}"{", os.R_OK" if look == "access" else ""})
            sys.setprofile(None)
            return names

        watch.load_begins(os.getcwd(), until="/nowhere/host.py")
        meanwhile = calls()
        watch.load_is_over()
        print(calls(), len(meanwhile) > 1, len(watch.questions()[0]))
        """,
        tmp_path,
    )
    asked = 2 if look == "lstat" else 1  # also whether the file is a link
    assert said == f"['look'] True {asked}\n"


# -- files that the stage only reads --------------------------------------------------------------

CRATE = pathlib.Path(__file__).parent.parent
READS_MANY = """
import concurrent.futures, contextlib, functools, importlib, json, os, pathlib, shutil, struct, subprocess, sys
import threading, time, types
has_table, library, stages, given = json.loads(sys.argv[1])
import incremental_python
import incremental_watch as watch
from incremental_watch import _hooks, _stage, _things

root, scratch = os.getcwd(), os.path.abspath("../scratch")
sys.path.insert(0, root)
told, hears_of = [], _stage.Seen.hears_of
def hears(seen, path):
    told.append(path)
    hears_of(seen, path)
_stage.Seen.hears_of = hears
watch.install([os.path.abspath("../host")], library=library)
if not has_table:
    _hooks.plain_reads = None
watch.before_stages(root, scratch)

READS = """ + repr("""
def reads(*paths, opens=open):
    found = []
    for path in ("first.txt", *paths):
        with contextlib.suppress(OSError):
            found.append(opens(path).read())
    return found
kept = {}
def keeps(*paths):
    kept.update(zip(paths, reads(*paths)[1:]))
gets = len
def hands(path):
    gets(open(path).read())
""") + """
exec(READS, globals())
def module(name, file, text=READS):
    made = sys.modules[name] = types.ModuleType(name)
    vars(made).update(vars(sys.modules["__main__"]), __name__=name, __file__=file)
    exec(compile(text, file, "exec"), vars(made))
    return made
def by_both(library):
    library.gets, library.hands = library.kept.setdefault, types.FunctionType(hands.__code__, vars(library))
    for one, path in [(hands, "data/one.txt"), (hands, "data/two.txt"), (library.hands, "table.txt")]:
        one(path)
def put(path, text, how="w"):
    with open(path, how) as file:
        file.write(text)
def by_others(does, *given):
    with watch.quiet():
        does(*given)
def in_a_fork(does, *given):
    if (child := os.fork()) == 0:
        does(*given)
        os._exit(0)
    os.waitpid(child, 0)
def reads_and_forks(before, after):
    child = None
    for path in [*before, None, *after]:
        if path is None:
            child = os.fork()
        elif not child:
            open(path).read()
    if child == 0:
        os._exit(0)
    os.waitpid(child, 0)
look_at = _things.Things.look_at
def breaks():
    def fails(*given):
        raise RuntimeError("a fault of the watch")
    _things.Things.look_at = fails
def in_a_thread(does, *given):
    thread = threading.Thread(target=does, args=given)
    thread.start()
    thread.join()

def look(path):
    try:
        at = os.stat(path)
    except OSError:
        return None
    return at.st_ino, at.st_size, at.st_mtime_ns, at.st_ctime_ns, at.st_dev

def path_by_path(record):
    # What a host does with the files that the record has by directory.
    plain = []
    for folder, (names, looks) in record.pop("plain").items():
        for name, then in zip(names.split("/"), struct.iter_unpack("<5Q", looks), strict=True):
            path = os.path.normpath(os.path.join(folder, name))
            plain.append(path)
            if look(path) != then:
                record["as_of"][path] = 0
            if os.path.isabs(path):
                record["dated"][path] = then[3]
    assert not {*plain} & {*record["own_changed"]}, "of these a host asks more than how they look"
    record["files"] = sorted([*record["files"], *plain])
    record["as_of"] = {path: bool(moment) for path, moment in record["as_of"].items()}
    del record["began"], record["ended"]
    return record, plain

found = []
for text in stages:
    watch.begin(root, scratch, *[[os.path.abspath(path) for path in given[what]] for what in ("files", "dirs")])
    try:
        exec(compile(text, os.path.abspath("pipeline.py"), "exec"), globals())
    finally:
        watch.pause()
    outs = [os.path.abspath(path) for path in given["outs"]]
    found.append(path_by_path(watch.finish_stage(outs, by_folder=has_table)))
    _things.Things.look_at = look_at
print()
print(json.dumps([found, len(told)]))
"""
# From one place in the code, as the table has only what is read from a place that is known. Each name is in one directory
# alone: Python hears of each that it did not find, and from then on of all that have this name.
IN_EACH_DIRECTORY = """
for at, names in [(".", ["table.txt"]), ("data", ["one.txt", "two.txt"]), ("..", ["link.txt"])]:
    {}
    reads(*names)
"""
# The system leaves a process in its directory where somebody gives that another name. What is then at the old one is another.
AS_IT_IS_RENAMED = """
def goes():
    for name in "first", "second", "third", "fourth":
        if name == "third":
            {}
        open(name).read()
os.chdir(at)
{}
os.chdir("..")
"""
RENAMES = "mv ../data ../moved; mkdir ../data; for name in third fourth; do printf decoy > ../data/$name; done"
BY_A_PROGRAM = f"subprocess.run(['sh', '-c', {RENAMES!r}], check=True)"
BY_OTHERS = """by_others(os.rename, root + "/data", root + "/moved")"""
RENAMED = {
    "by a program": ("data", AS_IT_IS_RENAMED.format(BY_A_PROGRAM, "goes()")),
    "by somebody else": ("data", AS_IT_IS_RENAMED.format(BY_OTHERS, "goes()")),
    "by somebody else, and made anew": (
        "data",
        AS_IT_IS_RENAMED.format(
            BY_OTHERS + "; by_others(shutil.copytree, root + '/moved', root + '/data')", "goes()"
        ),
    ),
    "by the stage": ("data", AS_IT_IS_RENAMED.format("os.rename('../data', '../moved')", "goes()")),
    "with one above it": ("data/deep", AS_IT_IS_RENAMED.format(BY_OTHERS, "goes(); os.chdir('..')")),
    "as a thread reads": ("data", AS_IT_IS_RENAMED.format(BY_OTHERS, "in_a_thread(goes)")),
}
# Each is what one stage after the other does, all of them in one process. `reads` opens first.txt and then the others from one
# place in its code, so that the table has these.
STAGES = {
    "one": ["reads('table.txt')"],
    "by its whole path": ["reads(os.path.abspath('table.txt'))"],
    "by odd paths": ["reads('./table.txt', 'data//one.txt', './/data/./two.txt', 'data/')"],
    "by way of the directory above": ["reads('data/../table.txt', 'led/../table.txt')"],
    "as bytes and as an object": ["reads(b'table.txt', pathlib.Path('data/one.txt'))"],
    "twice": ["reads('table.txt', 'table.txt')"],
    "from two places": ["reads('table.txt'); keeps('table.txt'); open('table.txt').read()"],
    "after a look": ["os.path.exists('table.txt'); reads('table.txt')"],
    "before a look": ["reads('table.txt'); os.path.exists('table.txt')"],
    "before a look for a link": ["reads('table.txt'); os.path.islink('table.txt')"],
    "after a list": ["os.listdir('data'); reads('data/one.txt')"],
    "through a link": ["reads('link')"],
    "through a link that is removed then": ["reads('link'); os.remove('link')"],
    "through a link that somebody else removes then": ["reads('link'); by_others(os.remove, 'link')"],
    "through a link that somebody else puts a file for": ["reads('link'); by_others(os.replace, 'table.txt', 'link')"],
    "through a link to a file that is written then": ["reads('link'); put('link.txt', 'new')"],
    "through a link to a file that is written by way of it": ["reads('link'); put('link', 'new')"],
    "through a link and by the file's own name": ["reads('link', 'link.txt', 'link')"],
    "through a link that leads somewhere else then": [
        "reads('link'); os.remove('link'); os.symlink('table.txt', 'link'); reads('link', 'data/one.txt')"
    ],
    "through a link that somebody else leads somewhere else": [
        "reads('link'); by_others(os.remove, 'link'); by_others(os.symlink, 'table.txt', 'link'); reads('link')"
    ],
    "through a link by two stages": ["reads('link', 'table.txt')", "reads('link')", "keeps('link')", "kept"],
    "a directory through a link that is removed then": ["reads('led/deep'); os.remove('led')"],
    "a directory through a link that somebody else removes then": ["reads('led/deep'); by_others(os.remove, 'led')"],
    "through a link on the way": ["reads('led/one.txt')"],
    "not there": ["reads('maybe.txt')"],
    "not there, and then made by a program": ["reads('table.txt', 'maybe.txt'); os.system('echo new > maybe.txt')"],
    "not there, and made by somebody else": [
        "reads('maybe.txt'); by_others(put, 'maybe.txt', 'new'); reads('maybe.txt')"
    ],
    "with nothing in it": ["reads('empty.txt')"],
    "no file": ["reads('data')"],
    "without the right to read it": ["reads('locked.txt')", "reads('locked.txt')"],
    "no file to read, one after the other": [
        "reads('table.txt', 'data', 'maybe.txt', 'link', 'locked.txt', 'led/deep', 'led/one.txt', 'data/two.txt')"
    ],
    "no file to read, as the first from there": [
        f"for path in ['{name}', 'table.txt', '{name}', 'data/one.txt']:\n"
        "    with contextlib.suppress(OSError):\n"
        "        open(path).read()"
        for name in ("link", "maybe.txt", "data", "locked.txt")
    ],
    "no file to read, as the last": [f"reads('table.txt', '{name}')" for name in ("maybe.txt", "data", "locked.txt")],
    "with a name of other letters": ["reads('\u00e4.txt', 'a\\nb.txt')"],
    "beside names that are no text": [
        "reads('table.txt', os.fsdecode(b'data/\\xff.txt'), 'data/one.txt'); os.path.exists(os.fsdecode(b'\\xfe'))",
        "reads('data/one.txt', 'table.txt'); os.listdir('data'); os.mkdir(os.fsdecode(b'data/\\xff.txt'))",
    ],
    "by an opener": ["reads('table.txt', opens=lambda path: open(path, opener=os.open))"],
    "by an opener that takes another one": [
        "reads('table.txt', opens=lambda path: open(path, opener=lambda _, how: os.open('data/one.txt', how)))"
    ],
    "by an opener that looks at it first": [
        "def looks(path, how):\n"
        "    os.path.exists(path)\n"
        "    return os.open(path, how)\n"
        "names = ['table.txt', 'link', 'maybe.txt', 'data', 'locked.txt', 'data/one.txt']\n"
        "reads(*names, opens=lambda path: open(path, opener=looks))"
    ],
    "by an opener that takes another one for what is not there": [
        "other = lambda _, how: os.open('data/one.txt', how)\n"
        "reads('table.txt', 'maybe.txt', 'link', 'data', opens=lambda path: open(path, opener=other))"
    ],
    "by an opener that opens none": [
        "def refuses(path, how):\n"
        "    raise OSError(path)\n"
        "reads('table.txt', 'maybe.txt', 'link', 'data/one.txt', opens=lambda path: open(path, opener=refuses))"
    ],
    "by os.open": ["reads('table.txt', opens=lambda path: os.fdopen(os.open(path, os.O_RDONLY)))"],
    "from an open directory": [
        "at = os.open('data', os.O_RDONLY)\n"
        "reads('one.txt', opens=lambda path: os.fdopen(os.open(path, os.O_RDONLY, dir_fd=at)))"
    ],
    "from another directory": ["os.chdir('data'); reads('one.txt'); os.chdir('..')"],
    "from another directory that it has open": [
        "reads('table.txt'); at = os.open('data', os.O_RDONLY); os.fchdir(at); reads('one.txt'); os.chdir('..')"
    ],
    "from one directory after the other": [IN_EACH_DIRECTORY.format("os.chdir(at)")],
    "from one directory after the other that it has open": [
        IN_EACH_DIRECTORY.format("os.fchdir(os.open(at, os.O_RDONLY))")
    ],
    "from one directory after the other where C code goes": [
        "import ctypes; C = ctypes.CDLL(None)",
        *(
            IN_EACH_DIRECTORY.format(f"C.{goes}")
            for goes in (
                "chdir(at.encode())",
                "fchdir(os.open(at, os.O_RDONLY))",
                "syscall(80, at.encode())",
                "syscall(81, os.open(at, os.O_RDONLY))",
            )
        ),
    ],
    "from one directory after the other where a walk of C code is": [
        "import ctypes; C = ctypes.CDLL(None)\n"
        "def here(*given):\n"
        "    with watch.quiet(): names = [one.name for one in os.scandir() if one.name.endswith('.txt')]\n"
        "    reads(*names)\n"
        "    return 0\n"
        "each = ctypes.CFUNCTYPE(ctypes.c_int, *[ctypes.c_void_p] * 4)(here)",
        "C.nftw(b'data', each, 8, 4)",
        "C.fts_open.restype = C.fts_read.restype = ctypes.c_void_p\n"
        "walk = ctypes.c_void_p(C.fts_open((ctypes.c_char_p * 2)(b'data'), 16, None))\n"
        "while C.fts_read(walk): here()\n"
        "C.fts_close(walk)",
    ],
    **{
        f"from a directory that is renamed {how}": [
            f"at = {at!r}\n"
            "for name in 'first', 'second', 'third', 'fourth': by_others(put, f'{at}/{name}', name)\n"
            "by_others(time.sleep, 0.05)",
            text,
        ]
        for how, (at, text) in RENAMED.items()
    },
    "and then written": ["reads('table.txt'); put('table.txt', 'new')"],
    "and then added to": ["reads('table.txt'); put('table.txt', 'new', 'a')"],
    "and then changed in place": ["reads('table.txt'); put('table.txt', 'new', 'r+')"],
    "and written before": ["put('table.txt', 'new'); reads('table.txt')"],
    "and then removed": ["reads('table.txt'); os.remove('table.txt')"],
    "and then renamed": ["reads('table.txt'); os.rename('table.txt', 'other.txt'); reads('other.txt')"],
    "and then replaced": ["reads('table.txt'); put('new.txt', 'new'); os.replace('new.txt', 'table.txt')"],
    "and then given another name": ["reads('table.txt'); os.link('table.txt', 'other.txt')"],
    "and the directory renamed": ["reads('data/one.txt'); os.rename('data', 'moved'); reads('moved/one.txt')"],
    "and the directory renamed and back": [
        "reads('data/one.txt'); os.rename('data', 'moved'); os.rename('moved', 'data'); put('data/new.txt', 'x')"
    ],
    "and the directory removed": ["reads('data/one.txt', 'data/deep/three.txt'); shutil.rmtree('data')"],
    "and the directory made anew": [
        "reads('data/one.txt'); shutil.rmtree('data'); os.mkdir('data')\n"
        "put('data/one.txt', 'new'); reads('data/one.txt')"
    ],
    "in a directory that the stage made": [
        "os.mkdir('new'); by_others(put, 'new/theirs.txt', 'x'); reads('new/theirs.txt')"
    ],
    "and written by its other name": ["reads('same.txt'); put('too.txt', 'new', 'r+')"],
    "and written by way of a link": ["reads('data/one.txt'); put('led/one.txt', 'new')"],
    "and removed by way of a link": ["reads('data/one.txt'); os.remove('led/one.txt')"],
    "and removed by its other name": ["reads('same.txt', 'table.txt'); os.remove('too.txt')"],
    "and written by its other name before": ["put('too.txt', 'new', 'r+'); reads('same.txt', 'table.txt')"],
    "in a directory that the stage renamed by way of a link": [
        "os.rename('led/deep', 'led/other'); put('led/other/new.txt', 'x'); reads('data/other/three.txt')"
    ],
    "by way of a link and written": ["reads('led/one.txt'); put('data/one.txt', 'new')"],
    "and then given other rights": ["reads('table.txt'); os.chmod('table.txt', 0o600)"],
    "and the directory given other rights": ["reads('data/one.txt'); os.chmod('data', 0o700)"],
    "and written by somebody else": ["reads('table.txt'); by_others(put, 'table.txt', 'new')"],
    "and written by somebody else before": ["by_others(put, 'table.txt', 'new'); reads('table.txt')"],
    "and written by somebody else between two reads": [
        "reads('table.txt'); by_others(put, 'table.txt', 'new'); reads('table.txt')"
    ],
    "and removed by somebody else": ["reads('table.txt'); by_others(os.remove, 'table.txt')"],
    "and the directory moved by somebody else": [
        "reads('data/one.txt'); by_others(os.rename, 'data', 'away'); by_others(os.rename, 'away', 'data')"
    ],
    "and written by a program": [
        "reads('table.txt'); subprocess.run(['sh', '-c', 'echo new > table.txt'], check=True)"
    ],
    "and removed by a program": ["reads('data/one.txt'); subprocess.run(['rm', '-r', 'data'], check=True)"],
    "and by a program": ["reads('table.txt'); subprocess.run(['cat', 'table.txt', 'data/one.txt'], check=True)"],
    "by the host's own code from the same place": [
        "for path, how in [('data/one.txt', contextlib.nullcontext), ('data/two.txt', contextlib.nullcontext),\n"
        "                  ('table.txt', watch.quiet)]:\n"
        "    with how(): open(path).read()"
    ],
    "by another thread": ["in_a_thread(reads, 'table.txt')"],
    "by many threads": [
        "with concurrent.futures.ThreadPoolExecutor(4) as pool:\n"
        "    [*pool.map(reads, ['table.txt', 'data/one.txt', 'data/two.txt'] * 20)]"
    ],
    "by many threads, among them what is no file to read": [
        "names = ['table.txt', 'data', 'maybe.txt', 'link', 'data/one.txt', 'locked.txt', 'data/two.txt']\n"
        "reads('data/deep/three.txt')\n"
        "with concurrent.futures.ThreadPoolExecutor(4) as pool:\n"
        "    [*pool.map(reads, names * 20)]"
    ],
    "as the last of a thread that goes on": [
        "over = threading.Event()\n"
        "def stays(path):\n"
        "    reads(path)\n"
        "    read.set()\n"
        "    over.wait(20)\n"
        "read = threading.Event()\n"
        "thread = threading.Thread(target=stays, args=['table.txt'])\n"
        "thread.start(); read.wait(20)",
        "over.set(); thread.join()",
    ],
    "by a thread that is about to open it as the stage ends": [
        "over, at = threading.Event(), threading.Event()\n"
        "def waits(path, how):\n"
        "    if path == 'table.txt':\n"
        "        at.set()\n"
        "        over.wait(20)\n"
        "    return os.open(path, how)\n"
        "opens = lambda path: open(path, opener=waits)\n"
        "thread = threading.Thread(target=lambda: reads('data/one.txt', 'table.txt', opens=opens))\n"
        "thread.start(); at.wait(20)",
        "over.set(); thread.join()",
    ],
    "by a forked process": ["reads('table.txt'); in_a_fork(reads, 'data/one.txt')"],
    "by a forked process from the same place": [
        "reads_and_forks(['data/one.txt', 'data/two.txt'], ['table.txt', 'data/deep/three.txt'])"
    ],
    "by a forked process that writes it": ["reads('table.txt'); in_a_fork(put, 'table.txt', 'new')"],
    "outside of the project": ["reads('../outside.txt', '../other/one.txt')"],
    "of the system": ["reads('/etc/passwd', '/proc/self/cmdline', '/dev/null')"],
    "beside compiled code": ["reads('__pycache__/words.txt')"],
    "of code": ["reads('helpers.py')"],
    "that are declared": ["reads('declared.txt', 'table.txt')"],
    "in a declared directory": ["reads('given/one.txt', 'table.txt')"],
    "that are outputs": ["reads('out.txt', 'out/one.txt', 'table.txt'); put('out.txt', 'new')"],
    "by two stages": ["reads('table.txt', 'data/one.txt')", "reads('table.txt')"],
    "by one of two stages": ["reads('table.txt')", "reads('data/one.txt')", "None"],
    "that a module keeps": [
        "module('tables', 'tables.py').keeps('table.txt', 'data/one.txt')",
        "sys.modules['tables'].kept",
        "None",
    ],
    "that a module keeps, and more of it from a later stage": [
        "module('tables', 'tables.py').keeps('table.txt', 'data/one.txt')",
        "reads('data/two.txt', 'table.txt'); sys.modules['tables'].keeps('data/deep/three.txt')",
        "reads('data/one.txt', 'link.txt'); sys.modules['tables'].kept",
        "None",
    ],
    "that one module of two keeps": [
        "module('tables', 'tables.py').keeps('table.txt', 'data/one.txt')",
        "module('others', 'others.py').keeps('data/two.txt', 'table.txt')",
        "sys.modules['others'].kept",
        "sys.modules['tables'].kept; reads('data/two.txt')",
        "None",
    ],
    "that a module keeps, and then written": [
        "module('tables', 'tables.py').keeps('table.txt', 'data/one.txt')",
        "sys.modules['tables'].kept; put('data/one.txt', 'new'); reads('table.txt')",
        "sys.modules['tables'].kept",
    ],
    "that the stage's own names keep": ["keeps('table.txt')", "kept", "None"],
    "that a library keeps": [
        "reads('data/one.txt')\n"
        "module('words', sys.prefix + '/lib/words.py').keeps('table.txt', 'data/two.txt')",
        "None",
    ],
    "by the same code of the project and of a library": [
        "by_both(module('theirs', sys.prefix + '/lib/theirs.py'))",
        "None",
    ],
    "as a module is imported": ["reads('data/two.txt'); import reader", "None", "import reader; reader.found"],
    "beside one that only an import reads": [
        "reads('data/two.txt', 'data/deep/three.txt'); import needs_alone",
        "reads('data/two.txt', 'table.txt')",
        "None",
    ],
    "before an import reads it too": ["reads('data/two.txt', 'data/one.txt'); import needs_alone", "None"],
    "after an import read it too": ["import needs_alone; reads('data/two.txt', 'data/one.txt')", "None"],
    "after an import of an earlier stage read it too": ["import needs_alone", "reads('data/two.txt', 'data/one.txt')"],
    "by a thread while a module is imported": [
        "at, over, goes, done = [threading.Event() for _ in range(4)]\n"
        "def other():\n"
        "    for path in ('data/one.txt', 'data/two.txt', 'table.txt'):\n"
        "        if path == 'table.txt': goes.set(); at.wait(20)\n"
        "        reads(path)\n"
        "    done.set(); over.set()\n"
        "thread = threading.Thread(target=other); thread.start()\n"
        "goes.wait(20)\n"
        "import waits; thread.join()",
        "None",
    ],
    "while another thread imports a module": [
        "at, over = threading.Event(), threading.Event()\n"
        "thread = threading.Thread(target=importlib.import_module, args=['waits']); thread.start()\n"
        "at.wait(20); reads('data/one.txt', 'data/two.txt', 'table.txt'); over.set(); thread.join()",
        "None",
    ],
    "and the watch has a fault as it looks at a library": [
        "module('words', sys.prefix + '/lib/words.py').reads('table.txt', 'data/one.txt'); breaks()",
        "None",
    ],
    "by a thread that an import left": [
        "goes = threading.Event()\n"
        "def later(*paths):\n"
        "    goes.wait(20)\n"
        "    reads(*paths)\n"
        "goes.set(); in_a_thread(later, 'data/two.txt', 'data/deep/three.txt'); goes.clear()\n"
        "import leaves\n"
        "goes.set(); leaves.thread.join()",
        "None",
    ],
}


@pytest.fixture
def project(tmp_path: pathlib.Path) -> Any:
    """Makes one project as the other, so that each of two processes has its own."""

    def make(name: str) -> pathlib.Path:
        root = tmp_path / name / "project"
        files = {
            **dict.fromkeys(("first.txt", "table.txt", "link.txt", "same.txt", "declared.txt", "out.txt"), "old"),
            **dict.fromkeys(("data/one.txt", "data/two.txt", "data/deep/three.txt", "out/one.txt"), "old"),
            **dict.fromkeys(("given/one.txt", "\u00e4.txt", "a\nb.txt", "__pycache__/words.txt"), "old"),
            **dict.fromkeys(("../outside.txt", "../other/one.txt"), "old"),
            "empty.txt": "",
            "locked.txt": "old",
            "helpers.py": "",
            "reader.py": "import __main__\nfound = __main__.reads('table.txt', 'data/one.txt')\n",
            "needs_alone.py": "import alone\n",
            "alone.py": "with open('data/one.txt') as file:\n    text = file.read()\n",
            "waits.py": "import __main__\n__main__.at.set()\n__main__.over.wait(20)\n",
            "leaves.py": "import __main__, threading\n"
            "thread = threading.Thread(target=__main__.later, args=['data/one.txt', 'table.txt'])\n"
            "thread.start()\n",
        }
        for path, text in files.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(text)
        (root / "locked.txt").chmod(0)
        (root / "link").symlink_to("link.txt")
        (root / "led").symlink_to("data")
        (root / "too.txt").hardlink_to(root / "same.txt")
        time.sleep(0.05)  # so that all of it is older than the stage
        return root

    return make


def records_of(root: pathlib.Path, library: str | None, stages: list[str], *, has_table: bool) -> Any:
    given = {"files": ["declared.txt", "given/one.txt"], "dirs": ["given"], "outs": ["out.txt", "out"]}
    env = {name: value for name, value in os.environ.items() if name not in {"LD_PRELOAD", "PYTHONPATH"}}
    places = [str(CRATE), *filter(None, [os.environ.get("PYTHONPATH")])]
    done = subprocess.run(
        [sys.executable, "-c", READS_MANY, json.dumps([has_table, library, stages, given])],
        cwd=root,
        env={**env, "PYTHONPATH": os.pathsep.join(places), "PYTHONDONTWRITEBYTECODE": "1"},
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    found, told = json.loads(done.stdout.splitlines()[-1].replace(str(root.parent), "ABOVE"))
    return [record for record, _ in found], [plain for _, plain in found], told


def without_times(records: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Without what differs between two projects that are made alike: when each file was changed,
    whether the system still had a thread that was over for Python, and in which order a stage names
    what earlier ones used."""
    said = "missed", "earlier_missed", "earlier_unseen"
    return [
        {
            **record,
            **{what: [sorted(re.split("[ ,;]+", text)) for text in record[what]] for what in said},
            "dated": sorted(record["dated"]),
            "ways": record["ways"].replace(" c-thread-left ", " "),
        }
        for record in records
    ]


@pytest.mark.parametrize("has_library", [True, False])
@pytest.mark.parametrize("what", STAGES)
def test_a_file_that_is_only_read_says_by_the_table_what_it_says_without(
    what: str, has_library: bool, project: Any, library: str
) -> None:
    given = library if has_library else None
    with_table, _, _ = records_of(project("one"), given, STAGES[what], has_table=True)
    without, _, _ = records_of(project("other"), given, STAGES[what], has_table=False)
    assert without_times(with_table) == without_times(without)


@pytest.mark.parametrize("has_library", [True, False])
def test_python_is_told_of_the_first_file_from_a_place_and_the_others_are_in_the_table(
    has_library: bool, project: Any, library: str
) -> None:
    root = project("one")
    names = [f"data/{number}.txt" for number in range(500)]
    for name in names:
        (root / name).write_text(name)
    time.sleep(0.05)
    (record,), (plain,), told = records_of(
        root, library if has_library else None, [f"reads(*{names})"], has_table=True
    )
    assert sorted(plain) == sorted(names)
    assert record["files"] == sorted(["first.txt", *names]) and not record["as_of"]
    assert told < 50


def test_a_file_looks_in_the_table_as_it_did_when_it_was_open(project: Any, library: str) -> None:
    """Python looks at each file that it opened, and that look is the one of what it read. A look before the open
    would be of a file that somebody can have changed since."""
    opens = """
with watch.quiet():
    one = os.open("data/one.txt", os.O_WRONLY | os.O_APPEND)
"""
    changes = """
def adds(event, given):
    if event == "open" and given[0] == "data/one.txt":
        os.write(one, b" and new")
sys.addaudithook(adds)
assert reads("table.txt", "data/one.txt")[2] == "old and new"
"""
    (_, record), _, _ = records_of(project("one"), library, [opens, changes], has_table=True)
    assert record["as_of"] == {"data/one.txt": True}, "a host takes it for changed"


def test_an_older_look_that_comes_last_is_not_lost(project: Any, library: str) -> None:
    """A thread opened the file before somebody replaced it, and looks at it only after another thread read the new one."""
    hands_out_slots = """
import ctypes
Waits = ctypes.CFUNCTYPE(ctypes.c_int, ctypes.c_char_p, ctypes.c_void_p)
*others, address = _stage._held.for_plain_reads
slots, asks = {}, Waits(address)
@Waits
def waits(path, slot):
    slots[path] = slot
    return asks(path, slot)
_stage._held.for_plain_reads = *others, ctypes.cast(waits, ctypes.c_void_p).value
"""
    comes_last = """
for path in "table.txt", "data/one.txt":
    if path == "data/one.txt":
        in_a_thread(reads, "table.txt", "link.txt", path)
        slot = slots[path.encode()]  # `struct waited`
        has_look, older = ctypes.c_int.from_address(slot), (ctypes.c_int64 * 5).from_address(slot + 24)
        assert has_look.value and older[1] == len("old")
        has_look.value = 0
    reads(path)
assert not any(one.endswith("data/one.txt") for one in told), "the table has it"
older[2] -= 1
has_look.value = 1
"""
    (_, record), _, _ = records_of(project("one"), library, [hands_out_slots, comes_last], has_table=True)
    assert record["as_of"] == {"data/one.txt": False}


@pytest.mark.parametrize("how", RENAMED)
def test_what_is_read_from_a_renamed_directory_is_named_where_it_is(how: str, project: Any, library: str) -> None:
    at, _ = RENAMED[how]
    stages = STAGES[f"from a directory that is renamed {how}"]
    (_, record), _, _ = records_of(project("one"), library, stages, has_table=True)
    now = at.replace("data", "moved")
    assert {f"{now}/third", f"{now}/fourth"} <= {*record["files"]}
    assert not {f"{at}/third", f"{at}/fourth"} & {*record["files"]}


def test_a_file_that_only_an_import_read_is_named_beside_the_others_of_its_directory(
    project: Any, library: str
) -> None:
    def used(name: str) -> tuple[list[dict[str, list[str]]], list[list[str]]]:
        records, plain, _ = records_of(project(name[:6]), library, STAGES[name], has_table=True)
        return [record["unreached"] for record in records], plain

    by_import = {"data/one.txt": ["alone"]}
    assert used("beside one that only an import reads") == (
        [by_import] * 3,
        [["data/two.txt", "data/deep/three.txt"], ["table.txt", "data/two.txt"], []],
    )
    assert used("before an import reads it too")[0][0] == {}
    assert used("after an import read it too") == ([{}, by_import], [["data/two.txt"], []])


@pytest.mark.parametrize(
    "work",
    [
        "os.path.exists('table.txt'); reads('table.txt')",
        "reads('table.txt'); os.path.exists('table.txt')",
    ],
)
def test_a_file_that_is_also_looked_at_is_in_the_record(work: str, project: Any, library: str) -> None:
    (record,), (plain,), _ = records_of(project("one"), library, [work], has_table=True)
    assert record["files"] == ["first.txt", "table.txt"] and plain == []


def test_the_looks_of_a_folder_are_those_of_the_files_at_their_names(tmp_path: pathlib.Path) -> None:
    for name in ("one.txt", "\u00e4 two.txt", "not for us.txt"):
        (tmp_path / name).write_text(name)
    (tmp_path / "not for us.txt").chmod(0)
    (tmp_path / "link.txt").symlink_to("one.txt")
    (tmp_path / "folder").mkdir()

    def look(name: str) -> bytes:
        at = (tmp_path / name).lstat()
        return struct.pack("<5Q", at.st_ino, at.st_size, at.st_mtime_ns, at.st_ctime_ns, at.st_dev)

    def looks(*names: str) -> bytes:
        return incremental_python.looks_of(str(tmp_path), "/".join(names))

    before = look("one.txt")
    assert looks("\u00e4 two.txt", "one.txt") == look("\u00e4 two.txt") + before
    for name in ("gone.txt", "link.txt", "folder", "not for us.txt"):
        assert looks(name, "one.txt") == bytes(40) + before, name
    (tmp_path / "one.txt").chmod(0o600)
    assert looks("one.txt") == look("one.txt") != before
    tmp_path.chmod(0o300)  # nobody may list it, and who knows a name finds the file
    assert looks("one.txt") == look("one.txt")
    tmp_path.chmod(0o700)
    assert incremental_python.looks_of(str(tmp_path / "gone"), "one.txt") == bytes(40)
