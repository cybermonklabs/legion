"""Plants one fault at a time in what the library does inside, where no exported function can be taken out for it, and runs
the tests that are to see it: each of them has to fail. One line per fault and failed test, with its message.

    python tests/plant_faults.py <scratch directory> [<fault>...]"""

from __future__ import annotations

import sys
import time
import pathlib

from leave_out import SOURCE, TESTS, build, failed, pytest

LOCK = """static void put(char kind, const struct part *parts, int count) {
    static _Atomic int busy;
    while (atomic_exchange(&busy, 1)) {}
    struct place *p = enter();
    if (p) put_in(p, kind, parts, count), leave();
    atomic_store(&busy, 0);
}"""

# name: (what the source says, what the fault makes of it, the tests that are to see it)
FAULTS = {
    "the hook leaves no mark of an import": ("        now = IMPORTS;\n", "        now = 0;\n", "started_python"),
    "a relative listing after an import is left out": (
        "return dir == AT_FDCWD && path && *path == '/';",
        "return dir == AT_FDCWD;",
        "started_python",
    ),
    "no library is of the project": ("int project = !installed(info->dlpi_name);", "int project = 0;", "of_the_project"),
    "no look is in a scanned directory": ("if (!count || dir != AT_FDCWD", "if (1 || !count || dir != AT_FDCWD", "os_scandir"),
    "a look at a directory in a scanned one is a read": (
        "if (answer || !S_ISREG(mode) || !in_scanned",
        "if (answer || !in_scanned",
        "os_scandir",
    ),
    "the stage process leaves out nothing that Python announced": (
        "    if (had & what) announced = had & ~what;\n    return dir == AT_FDCWD && (had & what);",
        "    return 0;",
        "what_python_announces",
    ),
    "sys._getframe clears the mark": (
        '!strcmp(event, "sys._getframe") ||',
        '!strcmp(event, "sys._getframe_not") ||',
        "what_python_announces",
    ),
    "no audit hook in the stage process": (
        "hooked = add && add(hear_python, NULL) == 0;",
        "hooked = 0;",
        "built_into_the_interpreter",
    ),
    "execveat names /proc/self/fd": ("            said = named;\n", "", "a_started_program_has_the_library"),
    "notes grow past RLIMIT_FSIZE": (
        "return K4(SYS_prlimit64, 0, RLIMIT_FSIZE, 0, &limit) || limit.rlim_cur == RLIM_INFINITY || size <= limit.rlim_cur;",
        "return &limit != NULL;",
        "may_not_grow",
    ),
    "a note changes errno": ("    put(kind, parts, 3);\n    errno = before;\n}", "    put(kind, parts, 3);\n    errno = 99;\n}", "errno"),
    "no library has the mark": ("verdict = memory_has_mark(info) ? OWN_CALLS : HEARD;", "verdict = HEARD;", "own_calls or loaded_later"),
    "a started program sees the variables": (
        "char **gone[2] = {watch, ours && !value[self_size] ? preload : NULL};",
        "char **gone[2] = {NULL, NULL};",
        "does_not_see_the_library",
    ),
    "the library hears every program": (
        "static int deaf(const char *path, int depth) {\n",
        "static int deaf(const char *path, int depth) {\n    if (path) return 0;\n",
        "can_not_be_heard or more_rights or script",
    ),
    "a #! line is not followed": ("b[1] == '!' && depth < 4", "b[1] == '!' && depth < 0", "script"),
    "a killed writer is not stepped over": (
        "uint64_t past = at + ((4 + (theirs & ~TAKEN) + 7) & ~7ull);",
        "uint64_t past = at;",
        "killed",
    ),
    "two writers can take one place": (
        "if (atomic_compare_exchange_strong(head, &theirs, (uint32_t)size | TAKEN)) {",
        "if ((atomic_store(head, (uint32_t)size | TAKEN), 1)) {",
        "200_threads",
    ),
    "a note takes a lock": (
        "static void put(char kind, const struct part *parts, int count) {\n    struct place *p = enter();\n"
        "    if (p) put_in(p, kind, parts, count), leave();\n}",
        LOCK,
        "signal_handler or fork_while",
    ),
    "a note is written past the map": ("if (at + total > p->length || (", "if ((", "no_place"),
    "the map is 1 GiB or nothing": ("for (; length >= 1ull << 22; length >>= 4) {", "for (; length >= 1ull << 30; length >>= 4) {", "little_address_space"),
    "the notes grow by a descriptor kept open": (
        "int fd = (int)K3(SYS_openat, AT_FDCWD, PATH_OF(p), O_RDWR | O_CLOEXEC);",
        "int fd = 3;",
        "closes_all",
    ),
    "the notes grow where the disk has no room": ("    if (got < 0) return 0;\n    while (ready < want", "    while (ready < want", "full_disk"),
    "watch_begin does not say why": ("    if (fd < 0) return -fd;\n", "    if (fd < 0) return 0;\n", "says_why"),
    "notes that can not be opened are used": (
        "    int fd = (int)K3(SYS_openat, AT_FDCWD, path, O_RDWR | O_CLOEXEC);\n    if (fd < 0) return NULL;\n",
        "    int fd = (int)K3(SYS_openat, AT_FDCWD, path, O_RDWR | O_CLOEXEC);\n    if (fd < 0) return into->notes = NULL, into;\n",
        "can_not_be_opened",
    ),
    "started programs get no library": (
        "if (!p || !self_size || verdict == BITS_32",
        "if (1 || !p || !self_size || verdict == BITS_32",
        "a_started_program_has_the_library",
    ),
    "a name that PATH gives nowhere is not noted": (
        "if (!at[n]) return put('p', &(struct part){file, length}, 1), 0;",
        "if (!at[n]) return 0;",
        "gives_nowhere",
    ),
    "a container is not noted": ('!strcmp(name, "docker")', '!strcmp(name, "docker-not")', "container"),
    "a new stage does not note the libraries again": (
        "    atomic_store(&here, p);\n    look_at_libraries(1);",
        "    atomic_store(&here, p);\n    look_at_libraries(0);",
        "in_each_stage",
    ),
}


def main() -> int:
    scratch = pathlib.Path(sys.argv[1])
    scratch.mkdir(parents=True, exist_ok=True)
    source = SOURCE.read_text()
    chosen = sys.argv[2:] or list(FAULTS)
    unseen = 0
    for number, name in enumerate(chosen):
        old, new, tests = FAULTS[name]
        if source.count(old) != 1:
            raise SystemExit(f"{name}: not once in watch.c: {old!r}")
        started = time.monotonic()
        library = scratch / f"fault-{number}.so"
        build(source.replace(old, new), library)
        pytest(library, scratch / f"fault-{number}.xml", str(TESTS), "-k", tests)
        bad = failed(scratch / f"fault-{number}.xml")
        unseen += not bad
        print(f"{name} ({time.monotonic() - started:.0f} s): {'SEEN' if bad else 'NOT SEEN'} by -k {tests!r}", flush=True)
        for test, message in sorted(bad.items()):
            print(f"    {test}: {message[:300]}", flush=True)
    print(f"{len(chosen) - unseen} of {len(chosen)} faults seen")
    return 1 if unseen else 0


if __name__ == "__main__":
    sys.exit(main())
