"""What C code and started programs used. A worker is started with the library, as a host does it, and
does some stages one after the other."""

from __future__ import annotations

import hashlib
import json
import os
import pathlib
import shlex
import shutil
import subprocess
import sys
import textwrap
import time
import zlib
from collections.abc import Callable

import pytest

import incremental_watch as watch
from incremental_watch import _explain, _stage

CRATE = pathlib.Path(__file__).parent.parent
WORKER = """
import json, os, sys, incremental_watch as watch
from incremental_watch import _library

root, scratch, stages, before = os.getcwd(), sys.argv[1], json.loads(sys.argv[2]), sys.argv[3]
raw, read = [], _library.Notes.read
def kept(notes):
    found = read(notes)
    raw.append([kind + text for kind, text in found[0]])
    return found
_library.Notes.read = kept
watch.install(own=[], keep=scratch + "/kept")
if before:
    exec(before)
watch.before_stages(root, scratch)
records = []
for stage in stages:
    watch.begin(root, scratch, aside=[scratch])
    try:
        exec(compile(stage, "<the stage>", "exec"), {})
    finally:
        watch.pause()
    records.append(watch.finish_stage())
print()
print(json.dumps([records, raw]))
"""
OWN_CALLS = """
long look(const char *path) {
    long answer;
    __asm__ volatile("syscall" : "=a"(answer) : "a"(257L), "D"(-100L), "S"(path), "d"(0L) : "rcx", "r11", "memory");
    return answer;
}
"""

type Stages = Callable[..., list[watch.Record]]


@pytest.fixture(scope="session")
def library(tmp_path_factory: pytest.TempPathFactory) -> str:
    made = tmp_path_factory.mktemp("library") / "watch.so"
    flags = shlex.split((CRATE / "watch/cflags").read_text())
    subprocess.run(["cc", *flags, "-o", made, CRATE / "watch/watch.c"], check=True)
    return watch.write_library(made.read_bytes(), str(tmp_path_factory.mktemp("cache")))


@pytest.fixture
def root(tmp_path: pathlib.Path) -> pathlib.Path:
    made = tmp_path / "project"
    (made / "notes").mkdir(parents=True)
    (made / "words.txt").write_text("old")
    (made / "notes/one.txt").write_text("one")
    return made


def do(
    root: pathlib.Path, library: str, *stages: str, before: str = "", **variables: str
) -> tuple[list[watch.Record], list[list[str]]]:
    given = {k: v for k, v in os.environ.items() if k not in {"LD_PRELOAD", "PYTHONPATH"}}
    given |= {"PYTHONPATH": str(CRATE), "PYTHONDONTWRITEBYTECODE": "1"} | variables
    texts = json.dumps([textwrap.dedent(stage) for stage in stages])
    done = subprocess.run(
        [
            sys.executable,
            "-c",
            WORKER,
            str(root.parent / "scratch"),
            texts,
            textwrap.dedent(before),
        ],
        cwd=root,
        env=watch.environment(given, library),
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    records, raw = json.loads(done.stdout.splitlines()[-1])
    return records, raw


@pytest.fixture
def stages(root: pathlib.Path, library: str) -> Stages:
    def run(*texts: str, **more: str) -> list[watch.Record]:
        return do(root, library, *texts, **more)[0]

    return run


def compiled(where: pathlib.Path, text: str, *flags: str) -> str:
    source = where / "source.c"
    source.write_text(text)
    subprocess.run(["cc", "-O1", "-o", where / "made", source, *flags], check=True)
    return str(where / "made")


def test_c_code_of_the_stage(stages: Stages) -> None:
    (one,) = stages("import sqlite3; sqlite3.connect('file:words.txt?mode=ro', uri=True).close()")
    assert one["files"] == ["words.txt", "words.txt-journal", "words.txt-wal"]
    assert one["missed"] == []


def test_what_python_opens_itself_is_not_noted_twice(root: pathlib.Path, library: str) -> None:
    ((one,), (*_, raw)) = do(
        root, library, "import os, wave; open('words.txt').read(); os.listdir('notes')"
    )
    assert (one["files"], one["dirs"]) == (["words.txt"], ["notes"])
    assert [line for line in raw if str(root) in line] == []


LISTS = "import os\nfor entry in os.scandir({}): {}"
OPENED = "os.open('notes', os.O_RDONLY)"


@pytest.mark.parametrize("place", ["'notes'", OPENED])
@pytest.mark.parametrize("look", ["entry.stat()", "entry.stat(follow_symlinks=False)"])
def test_a_look_by_an_entry_of_a_directory_is_a_read(
    place: str, look: str, root: pathlib.Path, stages: Stages
) -> None:
    (root / "notes/deep").mkdir()
    for one in stages(*[LISTS.format(place, look)] * 2):
        files = [file for file in one["files"] if file != "notes"]  # which it opens to list it
        assert (files, one["dirs"], one["missed"]) == (["notes/one.txt"], ["notes"], [])


def test_an_entry_of_which_nobody_asks_more_than_its_kind_is_no_read(stages: Stages) -> None:
    (one,) = stages(LISTS.format("'notes'", "entry.is_file(), entry.is_dir(), entry.inode()"))
    assert (one["files"], one["dirs"]) == ([], ["notes"])


def test_an_entry_that_is_gone_when_it_is_asked_is_a_look_that_found_nothing(
    root: pathlib.Path, stages: Stages
) -> None:
    (one,) = stages("""
        import os, subprocess
        (entry,) = os.scandir("notes")
        subprocess.run(["rm", "notes/one.txt"], check=True)
        try:
            entry.stat()
        except FileNotFoundError:
            pass
    """)
    assert one["files"] == [] and one["missed"] == []


def test_a_module_from_a_directory_that_was_listed_is_no_read(
    root: pathlib.Path, stages: Stages
) -> None:
    """The import system asks for the time of the source. The host looks at the code itself."""
    (root / "notes/plugin.py").write_text("")
    (one,) = stages("""
        import os, sys
        list(os.scandir("notes"))
        sys.path.insert(0, "notes")
        import plugin
    """)
    assert one["files"] == []


@pytest.mark.parametrize(
    "work",
    [
        LISTS.format("'notes'", "entry.stat()"),
        LISTS.format(OPENED, "entry.stat()"),
        f"import os\nos.close(os.open('one.txt', os.O_RDONLY, dir_fd={OPENED}))",
        f"import os\nos.stat('one.txt', dir_fd={OPENED})",
    ],
)
def test_what_the_host_does_in_a_stage_is_no_use_of_it(work: str, stages: Stages) -> None:
    host = f"""
        import sys
        from incremental_watch import _hooks
        _hooks.own = ("/the/host/",)
        sys.host = compile({work!r}, "/the/host/work.py", "exec")
    """
    (one, two) = stages("import sys; exec(sys.host, {})", work, before=host)
    assert "notes/one.txt" not in one["files"]
    assert "notes/one.txt" in two["files"]


def test_the_looks_of_the_watch_leave_no_note(root: pathlib.Path, library: str) -> None:
    for name in ("old", "gone", "from"):
        (root / "notes" / name).write_text("old")
    time.sleep(0.05)  # a directory that is older than the stage is listed by the watch
    work = """
        import os
        os.lstat("notes/one.txt")
        open("notes/new", "w").close()
        os.lstat("notes/old")
        open("notes/old", "a").close()
        open("notes/one.txt", "w").close()
        os.remove("notes/gone")
        os.rename("notes/from", "notes/to")
        os.mkdir("notes/made")
        for fails in (lambda: open("notes/to", "x"), lambda: os.remove("no"), lambda: os.mkdir("notes")):
            try:
                fails()
            except OSError:
                pass
    """
    (record,), raw = do(root, library, work)
    assert raw[-1] == []
    assert record["files"] == []


def test_a_program(stages: Stages) -> None:
    (one,) = stages("import subprocess; subprocess.run(['cat', 'words.txt'], check=True)")
    assert one["files"] == ["words.txt"]
    assert one["programs"] == [shutil.which("cat")]
    assert one["searched"] == ["cat"]
    assert "PATH" not in one["variables"]
    assert one["links"] == []
    assert one["missed"] == []


@pytest.mark.parametrize(
    "starts",
    [
        "import os; os.system('cat words.txt; ls notes; test -e maybe.txt || true')",
        "import os; os.popen('cat words.txt; ls notes; test -e maybe.txt || true').read()",
        """
        import subprocess
        line = 'cat words.txt; ls notes; test -e maybe.txt || true'
        subprocess.run(['sh', '-c', line], env={})
        """,
        """
        import subprocess, sys
        line = 'import os; open("words.txt"); os.listdir("notes"); os.path.exists("maybe.txt")'
        subprocess.run([sys.executable, '-c', line], env={}, check=True)
        """,
    ],
)
def test_what_a_program_and_those_that_it_starts_use(stages: Stages, starts: str) -> None:
    (one,) = stages(starts)
    assert "words.txt" in one["files"]
    assert "notes" in one["dirs"]
    assert "maybe.txt" in one["links"]
    assert one["missed"] == []


def test_a_program_that_lists_a_directory_above_the_project(
    root: pathlib.Path, stages: Stages
) -> None:
    (root.parent / "beside").mkdir()
    program, above, stage = stages(
        "import subprocess; subprocess.run(['ls', '..', '/', '../beside', '.'], check=True)",
        "import subprocess; subprocess.run(['ls', '..'], check=True)",
        "import os; os.listdir('..')",
    )
    assert program["dirs"] == sorted([".", str(root.parent / "beside")])
    assert above["dirs"] == []
    for name in ("node_modules", "package.json", "tsconfig.json", "jsconfig.json"):
        assert {f"/{name}", str(root.parent / name)} <= {*program["files"]}
        assert str(root.parent / name) in above["files"] and name not in above["files"]
    assert _stage._ABOVE in program["missed"] and _stage._ABOVE in above["missed"]
    assert stage["dirs"] == [str(root.parent)]
    assert stage["files"] == [] and _stage._ABOVE not in stage["missed"]


def test_a_file_that_a_program_changes(root: pathlib.Path, stages: Stages) -> None:
    (one,) = stages(
        "import os; os.system('cat words.txt; echo new >> words.txt; echo x > made.txt; cat made.txt')"
    )
    assert one["left"] == ["made.txt", "words.txt"]
    assert one["files"] == []


def test_a_file_that_a_program_puts_in_its_place(root: pathlib.Path, stages: Stages) -> None:
    (one,) = stages("import os; os.system('cat words.txt; echo new > .new; mv .new words.txt')")
    assert one["left"] == ["words.txt"]
    assert one["files"] == []


PUTS = {
    "a shell": """
        import subprocess
        line = "echo $$ > notes/tmp; mv notes/tmp notes/own.txt; ls notes; test -e notes/no"
        subprocess.run(["sh", "-c", line], capture_output=True)
        """,
    "a shell that lists first": """
        import subprocess
        line = "ls notes; test -e notes/no; echo $$ > notes/tmp; cp notes/tmp notes/own.txt; rm notes/tmp"
        subprocess.run(["sh", "-c", line], capture_output=True)
        """,
    "a shell that removes it first": """
        import subprocess
        line = "rm -f notes/own.txt; ls notes; test -e notes/no; echo $$ > notes/own.txt"
        subprocess.run(["sh", "-c", line], capture_output=True)
        """,
    "the stage after a program": """
        import os, subprocess
        subprocess.run(["touch", "notes/own.txt"])
        os.listdir("notes"), os.path.exists("notes/no")
        open("notes/own.txt", "w").write("own")
        """,
    "a forked process": """
        import multiprocessing, os
        def work():
            open("notes/own.txt", "w").write("own")
            os.listdir("notes"), os.path.exists("notes/no")
        child = multiprocessing.get_context("fork").Process(target=work)
        child.start(); child.join()
        """,
}


@pytest.mark.parametrize("way", PUTS)
def test_a_directory_where_a_program_puts_its_file_is_as_it_saw_it(
    way: str, root: pathlib.Path, stages: Stages
) -> None:
    """In its first run, and in a later one, which finds the file that it put there before: that
    is a name in the list for the ways that list before they write."""
    for is_later in (False, True):
        os.utime(root / "notes", (1, 1))
        (one,) = stages(PUTS[way])
        is_listed = is_later and way in ("a shell that lists first", "the stage after a program")
        assert one["dirs"] == ["notes"]
        assert one["made_in"] == ({} if is_listed else {"notes": ["own.txt"]})
        assert (one["files"], one["links"]) == ([], ["notes/no"])
        assert one["left"] == [path for path in one["got"] if path == "notes/own.txt"]
        assert one["as_of"].keys() == {"notes", "notes/no"}
        assert one["missed"] == []


@pytest.mark.parametrize("change", ["touch notes/other", "rm notes/one.txt"])
def test_a_directory_that_somebody_else_changes_beside_a_program_is_not(
    change: str, root: pathlib.Path, stages: Stages
) -> None:
    other = f"""
        import subprocess, sys
        line = "read go; {change}; echo done"
        pipe = subprocess.PIPE
        sys.other = subprocess.Popen(["sh", "-c", line], stdin=pipe, stdout=pipe)
        """
    text = """
        import subprocess, sys
        subprocess.run(["sh", "-c", "echo own > notes/own.txt; ls notes"], capture_output=True)
        assert sys.other.communicate(b"go\\n")[0] == b"done\\n"
        """
    os.utime(root / "notes", (1, 1))
    (one,) = stages(text, before=other)
    assert one["dirs"] == one["wrote_in"] == ["notes"]
    assert one["as_of"] == {}


def test_a_variable_that_a_program_asks_for(root: pathlib.Path, stages: Stages) -> None:
    asks = compiled(
        root.parent, '#include <stdlib.h>\nint main(void) { return getenv("LEVEL") == 0; }\n'
    )
    (one,) = stages(f"import subprocess; subprocess.run([{asks!r}], check=True)", LEVEL="1")
    assert "LEVEL" in one["variables"]


@pytest.mark.parametrize(
    "starts",
    [
        """
        import os
        child = os.fork()
        if not child:
            open('words.txt').read(); os.listdir('notes'); os.environ['LEVEL']
            os._exit(0)
        os.waitpid(child, 0)
        """,
        """
        import multiprocessing, os
        def work():
            open('words.txt').read(); os.listdir('notes'); os.environ['LEVEL']
        child = multiprocessing.get_context('fork').Process(target=work)
        child.start(); child.join()
        """,
    ],
)
def test_what_a_forked_process_uses(stages: Stages, starts: str) -> None:
    (one,) = stages(starts, LEVEL="1")
    assert one["files"] == ["words.txt"]
    assert one["dirs"] == ["notes"]
    assert "LEVEL" in one["variables"]


@pytest.mark.parametrize("is_there", [False, True])
def test_a_module_that_a_forked_process_looks_for(
    is_there: bool, root: pathlib.Path, stages: Stages
) -> None:
    """The process saw the names in the directory, so it knows that none is that of the module."""
    if is_there:
        (root / "notes/plugin.py").write_text("")
    (one,) = stages("""
        import multiprocessing, sys
        from importlib.util import find_spec
        sys.path.insert(0, "notes")
        with multiprocessing.get_context("fork").Pool(1) as pool:
            pool.map(find_spec, ["plugin"])
    """)
    assert "notes/plugin" in one["links"]
    assert one["got"].get("notes/plugin", "not known") == ("not known" if is_there else None)


def test_a_program_that_follows_a_link_to_nothing(root: pathlib.Path, stages: Stages) -> None:
    (root / "led").symlink_to("maybe")
    time.sleep(0.03)  # whoever sees the link knows that it is older
    (one,) = stages("import subprocess; subprocess.run(['test', '-e', 'led'])")
    assert (one["links"], one["got"]) == (["led"], {"led": "nowhere"})


def test_what_a_forked_process_removes_and_looks_for(stages: Stages) -> None:
    (one,) = stages("""
        import os
        child = os.fork()
        if not child:
            open('words.txt').read(); os.remove('words.txt')
            try:
                import plugin
            except ImportError:
                os._exit(0)
        os.waitpid(child, 0)
    """)
    assert one["left"] == ["words.txt"] and one["files"] == []
    assert "plugin.py" in one["links"]


def test_each_stage_has_its_own_record(stages: Stages) -> None:
    one, two, three = stages(
        "import os; os.system('cat words.txt')", "1", "import os; os.system('cat notes/one.txt')"
    )
    assert one["files"] == ["words.txt"]
    assert two["files"] == two["links"] == two["searched"] == []
    assert three["files"] == ["notes/one.txt"]


def test_programs_that_take_a_variable_by_themselves_are_named(stages: Stages) -> None:
    script, child = stages(
        "import subprocess; subprocess.run(['sh', '-c', '. ./level.sh'], check=False)",
        "import subprocess, sys; subprocess.run([sys.executable, '-m', 'level'], check=False)",
        LEVEL="1",
    )
    assert "LEVEL" not in script["variables"] + child["variables"]
    assert _explain.OF_PROGRAMS.format("sh") in watch.explain(script)
    names = {os.path.basename(path) for path in child["programs"]}
    assert all(name.startswith("python") for name in names)
    assert _explain.OF_PROGRAMS.format(", ".join(sorted(names))) in watch.explain(child)


def test_what_a_module_keeps_of_a_program_counts_for_a_later_stage(
    root: pathlib.Path, stages: Stages
) -> None:
    (root / "tables.py").write_text("text = None")
    keep = "import subprocess, tables; tables.text = subprocess.check_output(['cat', 'words.txt'])"
    _, two = stages(keep, "import tables; tables.text", before="import tables")
    assert two["files"] == two["earlier"] == ["words.txt"]


def test_a_program_that_is_not_linked_to_the_c_library_is_named(
    root: pathlib.Path, stages: Stages
) -> None:
    text = 'void _start(void) { __asm__("mov $60, %eax\\n xor %edi, %edi\\n syscall"); }\n'
    alone = compiled(root.parent, text, "-static", "-nostdlib", "-ffreestanding")
    (one,) = stages(f"import subprocess; subprocess.run([{alone!r}], check=True)")
    assert [line.split(": ")[0] for line in one["missed"]] == [f"nobody watched what {alone} used"]


def test_a_library_that_calls_the_kernel_itself_is_named(
    root: pathlib.Path, stages: Stages
) -> None:
    made = compiled(root.parent, OWN_CALLS, "-shared", "-fPIC")
    (one,) = stages(f"import ctypes; ctypes.CDLL({made!r}).look(b'words.txt')")
    assert [line.split(" can use")[0] for line in one["missed"]] == [made]


def test_a_library_loaded_before_the_stage_is_named_too(root: pathlib.Path, stages: Stages) -> None:
    made = compiled(
        root.parent,
        OWN_CALLS,
        "-shared",
        "-fPIC",
    )
    one, two = stages("1", "2", before=f"import ctypes; ctypes.CDLL({made!r})")
    for record in (one, two):
        assert [line.split(" can use")[0] for line in record["missed"]] == [made]


def test_a_program_that_was_not_found_is_not_named(stages: Stages) -> None:
    (one,) = stages("""
        import subprocess
        try:
            subprocess.run(['./no-such-program'])
        except FileNotFoundError:
            pass
        subprocess.run(['sh', 'no-such-script.sh'])
    """)
    assert one["missed"] == []
    assert one["files"] == ["no-such-program", "no-such-script.sh"]


def test_programs_do_not_see_the_library(root: pathlib.Path, stages: Stages) -> None:
    stages("""
        import os
        os.system("env | cut -d= -f1 > seen.txt")
        open("own.txt", "w").write(" ".join(os.environ))
    """)
    for name in ("seen.txt", "own.txt"):
        names = (root / name).read_text().split()
        assert "PATH" in names
        assert {"INCREMENTAL_WATCH", "LD_PRELOAD"}.isdisjoint(names)


def forms_of(value: str) -> dict[str, bytes]:
    """The value, and what someone can find it from by trying values."""
    texts = {"value": value.encode(), "name and value": f"LEVEL={value}".encode()}
    digests = {
        f"{kind} of the {what}": hashlib.new(kind, text, usedforsecurity=False).digest()[:8]
        for kind in ("md5", "sha1", "sha256", "sha512", "sha3_256", "blake2b", "blake2s")
        for what, text in texts.items()
    }
    for size in (8, 16, 20, 32):
        for what, text in texts.items():
            digest = hashlib.blake2b(text, digest_size=size).digest()[:8]
            digests[f"blake2b of {size} bytes of the {what}"] = digest
    for kind in b"\0bcdefgilmnprsuvwxEFNPSTX":  # as watch.c does it for a note of this kind
        for what, text in texts.items():
            seen = 1469598103934665603 ^ kind
            for byte in text:
                seen = (seen ^ byte) * 1099511628211 % (1 << 64)
            digests[f"watch.c's hash of the {what} for {chr(kind)!r}"] = seen.to_bytes(8)
    found = dict(texts)
    for name, digest in digests.items():
        found |= {name: digest, f"{name}, turned": digest[::-1]}
        found |= {f"{name}, in hex": digest.hex().encode()}
    return found | {"crc32 in hex": b"%08x" % zlib.crc32(texts["value"])}


def test_no_value_of_a_variable_is_written(root: pathlib.Path, library: str) -> None:
    copies = """
        import shutil
        before_copy = _library.Notes.read
        def copied(notes):
            shutil.copy(notes.path, f"{scratch}/{len(raw)}.copy")
            return before_copy(notes)
        _library.Notes.read = copied
    """
    asks = compiled(root.parent, '#include <stdlib.h>\nint main(void) { return !getenv("LEVEL"); }')
    records, raw = do(
        root,
        library,
        f"""
        import os, subprocess, sys
        level = os.environ["LEVEL"]
        os.environ["MORE"] = level
        subprocess.run([{asks!r}], check=True)
        subprocess.run(["sh", "-c", "echo $LEVEL"], capture_output=True)
        subprocess.run([sys.executable, "-c", "import os; os.getenv('LEVEL')"], check=True)
        subprocess.run(["env"], env={{**os.environ, "OTHER": level}}, capture_output=True)
        """,
        "import os; dict(os.environ)",
        before=copies,
        LEVEL="a value that nobody else has",
    )
    assert "LEVEL" in records[0]["of_project"] and "vLEVEL" in raw[1]  # 0 is before the stages
    written = {
        str(path): path.read_bytes()
        for path in (root.parent / "scratch").rglob("*")
        if path.is_file()
    }
    assert len([name for name in written if name.endswith(".copy")]) == len(raw)
    written["the records"] = json.dumps([records, raw]).encode()
    shown = [
        (where, name)
        for name, form in forms_of("a value that nobody else has").items()
        for where, data in written.items()
        if form in data
    ]
    assert shown == []


# A library that keeps a helper, which stages ask for files. (What a module of the project keeps counts for the later stages
# anyway.) The helper reads by itself, or by a program that it starts for each file.
TOOL = """
import os, subprocess

helper = None
def start(line):
    global helper
    pipe = subprocess.PIPE
    helper = subprocess.Popen(["sh", "-c", line], stdin=pipe, stdout=pipe, text=True)
    if line.endswith("&"):
        helper.wait()
def ask(path):
    print(path, file=helper.stdin, flush=True)
    return helper.stdout.readline().strip()
def end():
    helper.stdin.close()
    assert helper.stdout.read() == ""
    helper.wait()
"""
LOOP = "while read path; do read line < $path; echo $line; done"
HELPERS = {
    "its programs, as a child": "exec xargs -n 1 cat",
    "its programs, left behind": "exec 3<&0; xargs -n 1 cat <&3 &",
    "itself, as a child": LOOP + "; exit",
    "itself, left behind": f"exec 3<&0; ({LOOP}) <&3 &",
}


@pytest.fixture
def tool(root: pathlib.Path) -> Callable[..., list[watch.Record]]:
    for name in ("words.txt", "notes/one.txt"):
        (root / name).write_text(name + "\n")
    return lambda library, *texts, before="": do(
        root, library, *texts, before=f"import types; sys.modules['tool'] = tool = types.ModuleType('tool'); exec({TOOL!r}, vars(tool))\n"
        + textwrap.dedent(before),
    )[0]


@pytest.mark.parametrize("line", HELPERS.values(), ids=HELPERS)
def test_what_a_process_that_an_earlier_stage_left_reads_counts_for_the_stage_that_asks_it(
    library: str, line: str, tool: Callable[..., list[watch.Record]]
) -> None:
    ask = "import tool; assert tool.ask({0!r}) == {0!r}"
    first, second, third, last = tool(
        library,
        f"import tool; tool.start({line!r}); " + ask.format("notes/one.txt").removeprefix("import tool; "),
        ask.format("words.txt"),
        ask.format("notes/one.txt"),
        "1",
    )
    assert (first["files"], second["files"]) == (["notes/one.txt"], ["words.txt"])
    assert "notes/one.txt" in third["files"], "it was read for the first stage, and again for this one"
    assert "notes/one.txt" not in last["files"]
    goes_on = _stage._GOES_ON.partition("{")[0]
    assert [what for one in (first, second, third, last) for what in one["missed"] if goes_on in what] == []


def test_what_a_process_reads_between_two_stages_counts_for_the_next_one(
    library: str, tool: Callable[..., list[watch.Record]]
) -> None:
    before = """
    begin = watch.begin
    def asks_before_it_begins(*given, **more):
        if tool.helper:
            assert tool.ask("words.txt") == "words.txt"
        begin(*given, **more)
    watch.begin = asks_before_it_begins
    """
    first, second = tool(library, f"import tool; tool.start({LOOP!r}); tool.ask('notes/one.txt')", "1", before=before)
    assert (first["files"], second["files"]) == (["notes/one.txt"], ["words.txt"])
    assert first["began"] < second["as_of"]["words.txt"] < second["began"]


@pytest.mark.parametrize("way", ["as a child", "left behind"])
def test_what_a_forked_process_reads_after_its_stage_counts_for_the_next_one(
    library: str, way: str, tool: Callable[..., list[watch.Record]]
) -> None:
    forks = f"""
    import os, tool
    (asked, ask), (answered, answer) = os.pipe(), os.pipe()
    if os.fork() == 0:
        if {way == "left behind"} and os.fork():
            os._exit(0)
        os.read(asked, 1)
        os.write(answer, open("words.txt", "rb").read())
        os._exit(0)
    if {way == "left behind"}:
        os.wait()
    tool.helper = ask, answered
    """
    asks = "import os, tool; os.write(tool.helper[0], b'x'); assert os.read(tool.helper[1], 99) == b'words.txt\\n'"
    first, second = tool(library, forks, asks)
    assert (first["files"], second["files"]) == ([], ["words.txt"])
    assert second["missed"] == []


def test_a_program_that_nobody_hears_is_said_for_each_stage_beside_it(
    root: pathlib.Path, library: str, tool: Callable[..., list[watch.Record]]
) -> None:
    text = """
    static long call(long n, long a, long b, long c) {
        long answer;
        __asm__ volatile("syscall" : "=a"(answer) : "a"(n), "D"(a), "S"(b), "d"(c) : "rcx", "r11", "memory");
        return answer;
    }
    void _start(void) { char one; while (call(0, 0, (long)&one, 1) == 1) call(1, 1, (long)&one, 1); call(60, 0, 0, 0); }
    """
    alone = compiled(root.parent, text, "-static", "-nostdlib", "-ffreestanding")
    starts = f"import tool; tool.start('exec 3<&0; {alone} <&3 &'); assert tool.ask('a') == 'a'"
    first, second, third = tool(library, starts, "import tool; tool.ask('b'); tool.end()", "1")
    said = _stage._GOES_ON.format(alone)
    assert [said in one["missed"] for one in (first, second, third)] == [False, True, False]


def test_the_notes_go_once_nobody_can_write_into_them(
    root: pathlib.Path, library: str, tool: Callable[..., list[watch.Record]]
) -> None:
    lists = "import os; print(len([one for one in os.listdir(%r) if one.endswith('.notes')]), file=open('there', 'a'))"
    lists %= str(root.parent / "scratch")
    line = HELPERS["itself, left behind"]
    soon = "import time; time.sleep(0.3)"  # the kernel lets go of what an ended process had a moment after its pipes
    tool(library, f"import tool; tool.start({line!r}); {lists}", lists, f"import tool; {lists}; tool.end()", soon, lists)
    assert (root / "there").read_text().split() == ["1", "2", "2", "1"]


def test_no_notes_stay_behind(root: pathlib.Path, stages: Stages) -> None:
    stages("import os; os.system('cat words.txt')", "1")
    assert list((root.parent / "scratch").glob("*.notes")) == []


@pytest.mark.parametrize(
    ("line", "file"),
    [
        ("import sqlite3; sqlite3.connect('file:words.txt?mode=ro', uri=True)", "words.txt"),
        ("import os; [entry.stat() for entry in os.scandir('notes')]", "notes/one.txt"),
    ],
)
def test_what_python_does_not_announce_in_the_load(
    line: str, file: str, root: pathlib.Path, library: str
) -> None:
    (root / "project.py").write_text(line)
    host = root.parent / "host.py"
    host.write_text(
        textwrap.dedent("""
            import json, os, sys, incremental_watch as watch
            sys.path.insert(0, os.getcwd())
            watch.load_begins(os.getcwd(), until=__file__, library=sys.argv[1], scratch=sys.argv[2])
            import project
            watch.load_is_over()
            print(json.dumps([watch.questions()[0], watch.load_missed()]))
        """)
    )
    given = {**os.environ, "PYTHONPATH": str(CRATE), "PYTHONDONTWRITEBYTECODE": "1"}
    given.pop("LD_PRELOAD", None)
    done = subprocess.run(
        [sys.executable, str(host), library, str(root.parent / "scratch")],
        cwd=root,
        env=given,
        capture_output=True,
        text=True,
    )
    assert not done.returncode, done.stderr
    asked, missed = json.loads(done.stdout)
    assert {"file": file} in asked
    assert missed == []


def test_a_database_that_a_stage_holds_stays_locked(stages: Stages, root: pathlib.Path) -> None:
    """A process loses its locks on a file as soon as it closes the file anywhere. So nobody opens
    in this process what a stage found, neither while it runs nor when it is over."""
    tries = """
        import sqlite3
        import subprocess
        import sys
        import types

        held = sys.modules.setdefault("held", types.ModuleType("held"))
        other = "import sqlite3; sqlite3.connect('found.db', timeout=0).execute('begin immediate')"

        def is_refused():
            done = subprocess.run([sys.executable, "-c", other], capture_output=True, text=True)
            assert done.returncode == 0 or "locked" in done.stderr, done.stderr
            return done.returncode != 0
    """
    first = (
        tries
        + """
        held.connection = sqlite3.connect("found.db", isolation_level=None)
        held.connection.execute("create table if not exists words (word)")
        held.connection.execute("begin immediate")
        open("words.txt").read()
        subprocess.run(["cat", "words.txt"], check=True, capture_output=True)
        assert is_refused()
    """
    )
    second = (
        tries
        + """
        assert is_refused(), "the end of the stage before this one let go of it"
        open("found.db").close()
        assert not is_refused(), "the kernel keeps it now, and this test shows nothing"
    """
    )
    one, two = stages(first, second)
    for record in (one, two):
        assert "found.db" in {*record["files"], *record["left"]}
