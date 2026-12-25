"""Bun test targets that run one set of test files, or one set of grid rows, as several parts."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/bun:defs.bzl", "bun_test")

_GRID_CHUNK = 500

_GRID_CHECK = "holds every row Go's test writes"

def _part_name(name, index):
    return name if index == 0 else "%s_%d" % (name, index + 1)

def bun_test_parts(name, srcs, parts, **kwargs):
    """One bun_test per part of srcs, named name, then name_2, name_3 and so on.

    Loading fails unless each file of srcs is in exactly one part and every part holds only files
    of srcs.

    Args:
      name: the first part's name.
      srcs: every test file the parts run between them.
      parts: lists of test files, one list per part.
      **kwargs: passed to each bun_test.
    """
    held = {}
    for index, part in enumerate(parts):
        if not part:
            fail("%s: part %d holds no test file" % (_part_name(name, index), index + 1))
        for path in part:
            if path not in srcs:
                fail("%s: part %d holds %s, which is not one of the target's test files" % (_part_name(name, index), index + 1, path))
            held[path] = held.get(path, []) + [_part_name(name, index)]
    for path in srcs:
        names = held.get(path, [])
        if len(names) != 1:
            fail("%s: %s is in %s; each test file is in exactly one part" % (name, path, " and ".join(names) if names else "no part"))
    for index, part in enumerate(parts):
        bun_test(name = _part_name(name, index), srcs = part, **kwargs)

def _rows_pattern(starts):
    return "both writers write rows (%s) to " % "|".join([str(start + 1) for start in starts])

def bun_test_grid_parts(name, srcs, bounds, **kwargs):
    """One bun_test per range of the hard-break grid's rows, named name, then name_2 and so on.

    Every part runs all of srcs, the grid's test files, and selects its rows with Bun's
    --test-name-pattern by the first row of each 500-row chunk. Part n holds the chunks that start
    from bounds[n - 1] up to bounds[n]; the first part also holds the grid's check row, and the last
    holds every row no earlier part holds.

    Args:
      name: the first part's name.
      srcs: the grid's test files.
      bounds: the zero-based first row of each part, from 0 up, each a multiple of 500.
      **kwargs: passed to each bun_test.
    """
    if len(bounds) < 2 or bounds[0] != 0:
        fail("%s: the bounds are %s; the first part starts at row 0 and at least one more part follows" % (name, bounds))
    for index in range(1, len(bounds)):
        if bounds[index] <= bounds[index - 1] or bounds[index] % _GRID_CHUNK:
            fail("%s: bound %d is %d; each bound is a multiple of %d above the one before" % (name, index + 1, bounds[index], _GRID_CHUNK))
    held = []
    for index in range(len(bounds)):
        if index + 1 < len(bounds):
            starts = list(range(bounds[index], bounds[index + 1], _GRID_CHUNK))
            held += starts
            rows = _rows_pattern(starts)
            pattern = "^Go's grid (%s|%s)" % (_GRID_CHECK, rows) if index == 0 else "^Go's grid " + rows
        else:
            pattern = "^Go's grid (?!%s|%s)" % (_GRID_CHECK, _rows_pattern(held))
        bun_test(
            name = _part_name(name, index),
            srcs = srcs,
            bun_args = ["--test-name-pattern", shell.quote(pattern)],
            **kwargs
        )
