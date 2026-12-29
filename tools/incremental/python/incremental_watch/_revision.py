"""What build this package is of: the digest of its own source files.

The module of the engine (`core.so`) and this package decide together. Two builds of them do not
fail to work with each other, they answer differently, so a host asks both for their revision before
it begins: the module says which package lay beside it when it was built (`revision()` there), this
says what the package it imported is, and the host starts nothing where the two differ.

The digest, and not the commit, because the commit is not there to be read in four cases that all
happen: a package that was copied out of a source tree, which carries no build; a source tree with
an edit that is not committed, where the commit is the same and the files are not; a build in which
the checkout is one constant commit and the sources come as a patch, where the commit of the
checkout is the wrong one; and a package out of an sdist or a wheel, built where there was no git.
The files themselves are there in all four.

The rule, which `build.rs` of the crate `incremental-python` follows as well: every file below the
package's directory, by its name under that directory with `/` between the parts, in the order of
those names; for each, the length of the name (eight bytes, lowest first), the name, the length of
the content (the same eight bytes) and the content, all into one SHA-256. A directory named
`__pycache__`, a file whose name ends in `.pyc`, and a link count for nothing: a run of the tests
writes compiled files beside the sources, and they are of no build.
"""

from __future__ import annotations

import hashlib
import os
import pathlib

_held: str | None = None


def revision() -> str:
    """The revision of this package, worked out once in a process."""
    global _held  # noqa: PLW0603 - the digest of the files of this package, which do not change
    if _held is None:
        _held = of_the_package(pathlib.Path(__file__).parent)
    return _held


def of_the_package(directory: pathlib.Path) -> str:
    """The revision of the package in `directory`, by the rule that this module's text says."""
    whole = hashlib.sha256()
    for name, path in sorted(_files(directory)):
        content = path.read_bytes()
        whole.update(len(name).to_bytes(8, "little"))
        whole.update(name.encode())
        whole.update(len(content).to_bytes(8, "little"))
        whole.update(content)
    return whole.hexdigest()


def _files(directory: pathlib.Path) -> list[tuple[str, pathlib.Path]]:
    """Every file of the package, as its name under `directory` and its path."""
    found: list[tuple[str, pathlib.Path]] = []
    for at, dirs, names in os.walk(directory, followlinks=False):
        dirs[:] = [one for one in dirs if one != "__pycache__"]
        below = pathlib.Path(at)
        for name in names:
            path = below / name
            if not name.endswith(".pyc") and path.is_file() and not path.is_symlink():
                found.append((path.relative_to(directory).as_posix(), path))
    return found
