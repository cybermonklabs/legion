"""What this package hears that an earlier build of it did not, for the engine: it starts a unit once
more whose record is from a build without it."""

from __future__ import annotations

from typing import TypedDict


class Ability(TypedDict):
    name: str
    """It stays the same for good, and a record has the names of what its build could do."""
    lacks: str
    """What a record without it can have missed, for the user."""


# An earlier build could miss a file that C code read or looked for, what a module read as it was
# imported, and what a program read after its stage. Its record doesn't say so in each case, so this
# concerns each record.
ABILITIES: tuple[Ability, ...] = (
    {
        "name": "hears-c-code-and-imports",
        "lacks": "an earlier version did not hear each file that a stage uses",
    },
)
