"""The ways in which compile-time code can use an access right, as data: `surroundings.py` makes a module of each.

The recorder's table (`observer/tests/forms/rights.rs`) has these forms for a program that is watched, and more: calls that Lean's
library does not have, such as `access`, `truncate` by a path, the attributes of a file, a pipe, a watch on a directory, and those
of root. A module writes what it got, or the error, so each compiles to its end, and a wrong keep is another message.
"""

import dataclasses
import pathlib
import shutil
import subprocess

# The mode of what has the right, and without it. The one without gives it to all others, so the bits alone do not say who may.
READ, WRITE, RUN = (0o755, 0o377), (0o755, 0o577), (0o755, 0o677)


@dataclasses.dataclass
class Form:
    """`act` ends with the text that the module says. `at` is what loses the right, or gets it, or the directory that comes and
    goes. `is_kept` says that a module that did it with the right is kept where nothing changes, and `is_kept_without` that one
    is that was refused. A module that wrote compiles each time, and so does one whose record can't say all that it asked."""

    act: str
    at: str
    modes: tuple
    is_kept: bool = False
    is_kept_without: bool = False


def opened(path, mode):
    return f'let _ ← IO.FS.Handle.mk "{{d}}/{path}" .{mode}; return "well"'


FORMS = {
    # a file that is there
    "Read": Form('return ← IO.FS.readFile "{d}/a"', "a", READ, True),
    "OpenRead": Form(opened("a", "read"), "a", READ, True),
    "OpenWrite": Form(opened("empty", "write"), "empty", WRITE),
    "OpenReadWrite": Form(opened("a", "readWrite"), "a", WRITE, True),
    "OpenAppend": Form(opened("empty", "append"), "empty", WRITE),
    "Library": Form('Lean.loadDynlib "{d}/a"; return "well"', "a", READ),
    "Tool": Form('return (← IO.Process.output {{cmd := "{d}/tool"}}).stdout', "tool", RUN),
    # the names in a directory
    "New": Form(opened("s/new", "write"), "s", WRITE),
    "NewAlone": Form(opened("s/new", "writeNew"), "s", WRITE),
    "NewAtEnd": Form(opened("s/new", "append"), "s", WRITE),
    "NewByLink": Form(opened("link", "write"), "s", WRITE),
    # nothing is at that path before and after, but with the directory something can be made there
    "NewBelowNothing": Form(opened("none/new", "write"), "none", WRITE),
    "NewDirectory": Form('IO.FS.createDir "{d}/s/new"; return "well"', "s", WRITE),
    "HardLink": Form('IO.FS.hardLink "{d}/a" "{d}/s/new"; return "well"', "s", WRITE),
    "MoveIn": Form('IO.FS.rename "{d}/a" "{d}/s/new"; return "well"', "s", WRITE),
    "MoveOver": Form('IO.FS.rename "{d}/a" "{d}/s/a"; return "well"', "s", WRITE),
    "MoveOut": Form('IO.FS.rename "{d}/s/a" "{d}/t/new"; return "well"', "s", WRITE),
    "MoveDirectory": Form('IO.FS.rename "{d}/s/full" "{d}/t/full"; return "well"', "s/full", WRITE),
    "Remove": Form('IO.FS.removeFile "{d}/s/a"; return "well"', "s", WRITE),
    "RemoveDirectory": Form('IO.FS.removeDir "{d}/s/empty"; return "well"', "s", WRITE),
    # a directory that is opened, listed or gone through
    "OpenDirectory": Form(opened("s", "read"), "s", READ, True),
    "List": Form('return toString (← System.FilePath.readDir "{d}/s").size', "s", READ, True, True),
    "Walk": Form('return toString (← System.FilePath.walkDir "{d}/s").size', "s", READ, False, True),
    "Enter": Form('IO.Process.setCurrentDir "{d}/s"; IO.Process.setCurrentDir "../../.."; return "well"', "s", RUN),
    "StartThere": Form('let o ← IO.Process.output {{cmd := "/bin/true", cwd := some "{d}/s"}}; return s!"{{o.exitCode}} {{o.stderr}}"', "s", RUN),
    "Below": Form('return ← IO.FS.readFile "{d}/s/a"', "s", RUN, True),
    "BelowNothing": Form('return ← IO.FS.readFile "{d}/s/none"', "s", RUN, True),
    "Size": Form('return toString (← System.FilePath.metadata "{d}/s/a").byteSize', "s", RUN),
    "SizeOfLink": Form('return toString (← System.FilePath.symlinkMetadata "{d}/s/a").byteSize', "s", RUN),
    "There": Form('return toString (← System.FilePath.pathExists "{d}/s/a")', "s", RUN, True),
    "IsDirectory": Form('return toString (← System.FilePath.isDir "{d}/s/full")', "s", RUN),
    "RealPath": Form('return ((← IO.FS.realPath "{d}/s/a").fileName).getD "none"', "s", RUN),
    "LibraryBelow": Form('Lean.loadDynlib "{d}/s/none.so"; return "well"', "s", RUN),
}

SAID = """import Lean.Elab.Command

run_cmd do
  match ← (do {} : IO String).toBaseIO with
  | .ok said => Lean.logInfo said
  | .error e => Lean.logInfo m!"{{toString e}}"
"""


def sources():
    """The module of each form, by its path."""
    return {f"Garden/{name}.lean": SAID.format(form.act.format(d=f"forms/{name}")) for name, form in FORMS.items()}


def make(tree, has_right, others=False):
    """Makes the files of all forms anew, with the right or without it. With `others` everybody else loses all rights beside."""
    root = pathlib.Path(tree) / "forms"
    if root.exists():
        subprocess.run(["chmod", "-R", "u+rwX", root], check=True)
        shutil.rmtree(root)
    for name, form in FORMS.items():
        of = root / name
        for path in ("s/empty", "s/full/below", "t"):
            (of / path).mkdir(parents=True)
        for path, text in {"a": "old\n", "s/a": "old\n", "empty": "", "tool": "#!/bin/sh\necho ran\n"}.items():
            (of / path).write_text(text)
        (of / "tool").chmod(0o755)
        (of / "link").symlink_to("s/new")
        if others:
            for path in ("a", "empty", "s/a", "tool", "s", "t"):
                (of / path).chmod((of / path).stat().st_mode & 0o700)
        if form.at == "none":
            if has_right:
                (of / "none").mkdir()
            continue
        (of / form.at).chmod(form.modes[not has_right] & (0o700 if others else 0o777))
