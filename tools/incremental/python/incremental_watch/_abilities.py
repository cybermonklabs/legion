"""What this package hears that an earlier build of it did not, for the engine: it starts a unit once
more whose record is from a build that could have missed something."""

from __future__ import annotations

from typing import TypedDict


class Ability(TypedDict):
    name: str
    """It stays the same for good, and a record has the names of what its build could do."""
    lacks: str
    """What a record without it can have missed, for the user."""
    told_by: str
    """What is in such a record, as JSON has it, where the stage did what could be missed."""


ABILITIES: tuple[Ability, ...] = (
    {
        "name": "hears-c-code",
        "lacks": "an earlier version did not hear what C code read in the process of the stage",
        "told_by": "C code that was loaded can have read files",
    },
    {
        "name": "notes-on-overlay",
        "lacks": "an earlier version could miss what a program read after its stage was over",
        "told_by": '"programs": ["',
    },
)
