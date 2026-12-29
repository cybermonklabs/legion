"""Which paths are the project's concern."""

from __future__ import annotations

import errno
import functools
import os
import posix
import sys
from collections.abc import Iterable

_SYSTEM = (
    "/usr",
    "/bin",
    "/sbin",
    "/lib",
    "/lib64",
    "/etc",
    "/proc",
    "/sys",
    "/dev",
    "/var/cache",
)
STANDARD_LIBRARY = ("<frozen ", os.path.dirname(os.__file__) + "/")


class Places:
    """What is installed, and what the host keeps for itself. The rest counts.

    A project can lie inside a directory of the system, as `/usr/src/app` does in many containers.
    Below the root only what is installed below the root is left out.
    """

    def __init__(self, root: str, own: Iterable[str], entries: Iterable[str]) -> None:
        """`entries` has the places from which modules are imported."""
        self.root = root.rstrip("/") + "/"
        self.own = tuple(os.path.join(path, "") for path in own)
        found = dict.fromkeys(
            os.path.join(place, "")
            for path in (*_SYSTEM, sys.prefix, sys.base_prefix, *self.own)
            for place in (path, os.path.realpath(path))
        )
        for entry in entries:
            path = os.path.join(entry, "")
            if not path.startswith(self.root) and not self.root.startswith(path):
                found[path] = None
        self._installed = tuple(found)
        self._below = tuple(place for place in found if place.startswith(self.root))

    def is_installed(self, path: str) -> bool:
        if path.startswith(self.root):
            return path.startswith(self._below)
        return path.startswith(self._installed)

    def is_above(self, path: str) -> bool:
        """Whether the root lies in this directory."""
        whole_path = path.rstrip("/") + "/"
        return whole_path != self.root and self.root.startswith(whole_path)

    def is_own(self, path: str) -> bool:
        return path.startswith(self.own)

    def short(self, path: str) -> str:
        """The path from the root, where it lies below it."""
        if path.startswith(self.root):
            return path[len(self.root) :]
        return "." if path + "/" == self.root else path


def places(root: str, own: Iterable[str] = ()) -> Places:
    entries = tuple(os.path.abspath(entry) for entry in sys.path if entry)
    return _places(root, tuple(own), entries)


# It is the same for each stage of a process, and to find it takes longer than all else at a begin.
_places = functools.lru_cache(maxsize=4)(Places)


def whole(path: str | bytes | os.PathLike[str] | os.PathLike[bytes]) -> str:
    """The path from the top of the file system."""
    name = path if type(path) is str else os.fsdecode(path)
    if name[:1] != "/":
        try:
            name = f"{posix.getcwd()}/{name}"
        except OSError:  # the directory was deleted, and nothing can be there
            return name
    return normal(name)


def normal(path: str) -> str:
    """The same path without `.`, `..` and double slashes."""
    if "/.." in path and not _is_plain(path):
        return path
    if "/." in path or "//" in path or path[-1:] == "/":
        return os.path.normpath(path)
    return path


def _is_plain(path: str) -> bool:
    """Whether each `..` in it leads back to where the text says. The parent of a link is where the
    link points, and there is none of what is not there."""
    before = "/"
    for part in path.split("/"):
        if part == "..":
            try:
                posix.readlink(before)
            except OSError as error:
                if error.errno != errno.EINVAL:
                    return False
            else:
                return False
        before = os.path.normpath(f"{before}/{part}")
    return True


def on_path(program: str) -> str | None:
    """The file that `PATH` gives for this name."""
    for place in posix.environ.get(b"PATH", b"").split(b":"):
        path = os.fsdecode(os.path.join(place, os.fsencode(program)))
        if posix.access(path, os.X_OK) and not os.path.isdir(path):
            return path
    return None


def there(path: str, *, follow: bool = True) -> os.stat_result | None:
    """What is at the path. Nobody is told of this look."""
    try:
        return posix.stat(path, follow_symlinks=follow)
    except (OSError, ValueError):
        return None
