"""What the tests of the C library take from the machine that they run on: the flags that build watch/watch.c, and the
calls of the tests that the machine's kernel or C library does not have."""

from __future__ import annotations

import pathlib
import platform
import shlex
from collections.abc import Iterable

import pytest

CRATE = pathlib.Path(__file__).resolve().parent.parent
MACHINE = platform.machine()

# The flags of watch/watch.c on each machine, as build.rs takes them.
FLAGS = {"x86_64": "watch/cflags", "aarch64": "watch/cflags-aarch64"}


def cflags() -> list[str]:
    return shlex.split((CRATE / FLAGS[MACHINE]).read_text())


# The system calls that the kernel on arm64 has only in a later form: openat for open and creat, newfstatat for stat and
# so on. Its table, that of include/uapi/asm-generic/unistd.h, has none of these (tests/programs/machine.h).
NOT_ON_ARM64 = frozenset(
    "open creat stat lstat access readlink mkdir mknod rename unlink rmdir link symlink chmod chown lchown utime utimes"
    " futimesat getdents".split()
)
# The calls of the tests that ask for a version of glibc from before 2.17, the first version on arm64: there realpath,
# posix_spawn, posix_spawnp, nftw and nftw64 each have one version, and __secure_getenv none.
BEFORE_2_17 = frozenset(
    "old_realpath old_posix_spawn old_posix_spawnp old_nftw old_nftw64 __secure_getenv".split()
)


def missing(call: str, machine: str = MACHINE) -> str | None:
    """Why the machine has no `call`, as the tests name one (`syscall-open`, `old_realpath-buffer`, `stat`), or None
    where it has it."""
    if machine != "aarch64":
        return None
    function, _, variant = call.partition("-")
    if function == "syscall" and variant in NOT_ON_ARM64:
        return f"the kernel on arm64 has no system call {variant}, only a later form of it"
    if function in BEFORE_2_17:
        return f"glibc on arm64 begins at version 2.17 and has no {function.removeprefix('old_')} from before it"
    return None


def marks(name: str) -> list:
    """The marks of a test of the call `name`: a skip, and why, where the machine does not have it."""
    reason = missing(name)
    return [pytest.mark.skip(reason=reason)] if reason else []


def call(name: str, *values: object):
    """A parameter of a test whose first value is a call, with its `marks`."""
    return pytest.param(name, *values, marks=marks(name))


def calls(names: Iterable[str]) -> list:
    """The parameters of a test, each a call: `call` of each."""
    return [call(name) for name in names]
