"""Hears what a stage uses and did not declare: files, directories, variables and programs.

A host is a program that runs the stages of a project in Python. It starts the process in which
stages run with the variables of `environment`, calls `install` and `before_stages` there, and for
each stage `begin`, `pause` when the stage's own code is over, and `finish_stage`, which gives what
the stage used as a `Record`. `explain` puts one in words. In the process that loads the project it
calls `load_begins` and `load_is_over`, and asks `questions`.

This package decides nothing and keeps nothing: what a record means for the next run is up to the
engine. It knows nothing of the host.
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
