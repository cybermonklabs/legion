"""Hears what a stage uses and did not declare: files, directories, variables and programs.

A host is a program that runs the stages of a project in Python. It starts the process in which
stages run with the variables of `environment`, calls `install` and `before_stages` there, and for
each stage `begin`, `pause` when the stage's own code is over, and `finish_stage`, which gives what
the stage used as a `Record`. `explain` puts one in words. In the process that loads the project it
calls `load_begins` and `load_is_over`, and asks `questions`.

This package decides nothing and keeps nothing: what a record means for the next run is up to the
engine. It knows nothing of the host.

`missed` in a record says what nobody could watch. These uses are in no record, and nothing says so:

- a variable that a started program takes from its environment without the C library's `getenv`, as
  a shell and Python do;
- a look by `posix.stat` and the like, where the project does not go through `os`;
- a call of the kernel whose number a library computes, or that is another one than `openat`;
- what an earlier stage of the same process read and left where no module of the project shows it: in
  C code, or in a library that the project gave it to after it had read it;
- what a thread or a forked process does after its stage is over;
- the time of a file: its content counts, whoever asked for either.
"""

from __future__ import annotations

from incremental_watch._explain import explain
from incremental_watch._library import environment
from incremental_watch._library import write as write_library
from incremental_watch._load import (
    kept_by_a_library,
    load_begins,
    load_goes_on,
    load_is_over,
    load_missed,
    questions,
)
from incremental_watch._stage import (
    Record,
    before_stages,
    begin,
    finish_stage,
    install,
    pause,
)

__all__ = [
    "Record",
    "before_stages",
    "begin",
    "environment",
    "explain",
    "finish_stage",
    "install",
    "kept_by_a_library",
    "load_begins",
    "load_goes_on",
    "load_is_over",
    "load_missed",
    "pause",
    "questions",
    "write_library",
]
